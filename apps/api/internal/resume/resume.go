// Package resume handles resume upload, text extraction and AI (ATS) analysis.
package resume

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/badge"
	"github.com/abhyx/abhyx/apps/api/internal/company"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/aiclient"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/pdftext"
	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/background"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/filestore"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
	"github.com/abhyx/abhyx/apps/api/internal/readiness"
)

type Resume struct {
	ID              string    `db:"id" json:"id"`
	Status          string    `db:"status" json:"status"`
	ATSScore        *float64  `db:"ats_score" json:"ats_score"`
	ExtractedSkills []string  `db:"extracted_skills" json:"extracted_skills"`
	KeywordGaps     []string  `db:"keyword_gaps" json:"keyword_gaps"`
	AISummary       *string   `db:"ai_summary" json:"ai_summary"`
	IsCurrent       bool      `db:"is_current" json:"is_current"`
	UploadedAt      time.Time `db:"uploaded_at" json:"uploaded_at"`
}

type repository interface {
	InsertProcessing(ctx context.Context, q db.Querier, userID, fileURL string) (string, error)
	MarkAnalyzed(ctx context.Context, q db.Querier, id string, a *aiclient.ResumeAnalysis) error
	MarkFailed(ctx context.Context, q db.Querier, id string) error
	List(ctx context.Context, q db.Querier, userID string) ([]Resume, error)
}

type pgRepository struct{}

func (pgRepository) InsertProcessing(ctx context.Context, q db.Querier, userID, fileURL string) (string, error) {
	id, _, err := db.Scalar[string](ctx, q,
		`INSERT INTO resumes (user_id, file_url, status) VALUES ($1,$2,'processing') RETURNING id::text`, userID, fileURL)
	return id, err
}

func (pgRepository) MarkAnalyzed(ctx context.Context, q db.Querier, id string, a *aiclient.ResumeAnalysis) error {
	gaps := append(append([]string{}, a.SkillsMissing...), a.KeywordGaps...)
	// is_current flips on in the same statement; the DB trigger clears the previous current resume.
	_, err := q.Exec(ctx, `UPDATE resumes SET status='analyzed', ats_score=$2, extracted_skills=$3, keyword_gaps=$4, ai_summary=$5, is_current=TRUE WHERE id=$1`,
		id, a.ATSScore, a.SkillsPresent, gaps, a.Summary)
	return err
}

func (pgRepository) MarkFailed(ctx context.Context, q db.Querier, id string) error {
	_, err := q.Exec(ctx, `UPDATE resumes SET status='failed' WHERE id=$1`, id)
	return err
}

func (pgRepository) List(ctx context.Context, q db.Querier, userID string) ([]Resume, error) {
	return db.Select[Resume](ctx, q, `
		SELECT id, status::text AS status, ats_score::float8 AS ats_score, extracted_skills, keyword_gaps, ai_summary, is_current, uploaded_at
		FROM resumes WHERE user_id = $1 ORDER BY uploaded_at DESC`, userID)
}

// ---------- service ----------

type analyzer interface {
	AnalyzeResume(ctx context.Context, in aiclient.ResumeRequest) (*aiclient.ResumeAnalysis, error)
}

type tierReader interface {
	Weights(ctx context.Context, q db.Querier, id string) (*company.TierWeights, error)
}

// RoadmapGenerator is implemented by roadmap.Service.
type RoadmapGenerator interface {
	GenerateForUser(ctx context.Context, userID, tierID string, resumeGaps []string, weeks int, targetDate string) error
}

type Deps struct {
	DB        db.DB
	AI        analyzer
	Extractor pdftext.Extractor
	Files     filestore.Store
	Badges    badge.Checker
	Readiness readiness.Recomputer
	Roadmaps  RoadmapGenerator
	BG        background.Runner
	Log       *slog.Logger
}

type Service struct {
	Deps
	repo  repository
	tiers tierReader
}

func NewService(d Deps) *Service {
	return &Service{Deps: d, repo: pgRepository{}, tiers: company.Repository{}}
}

type UploadInput struct {
	UserID, FileName, TargetTierID string
	Data                           []byte
}

type UploadResult struct {
	ResumeID      string   `json:"resume_id"`
	Status        string   `json:"status"`
	ATSScore      float64  `json:"ats_score"`
	SkillsPresent []string `json:"skills_present"`
	SkillsMissing []string `json:"skills_missing"`
	KeywordGaps   []string `json:"keyword_gaps"`
	Summary       string   `json:"summary"`
}

func (s *Service) Upload(ctx context.Context, in UploadInput) (*UploadResult, error) {
	if len(in.Data) == 0 {
		return nil, apperr.BadRequest("Uploaded file is empty")
	}
	// The Content-Type header is client-controlled; check the real magic bytes too.
	if !pdftext.IsPDF(in.Data) {
		return nil, apperr.New(http.StatusUnsupportedMediaType, "Only PDF files are accepted")
	}
	url, err := s.Files.Save(in.FileName, in.Data)
	if err != nil {
		return nil, err
	}
	id, err := s.repo.InsertProcessing(ctx, s.DB, in.UserID, url)
	if err != nil {
		return nil, err
	}
	fail := func() {
		if err := s.repo.MarkFailed(context.WithoutCancel(ctx), s.DB, id); err != nil {
			s.Log.Warn("could not mark resume failed", "resume_id", id, "err", err)
		}
	}

	text, err := s.Extractor.Extract(in.Data)
	if err != nil {
		s.Log.Warn("resume text extraction failed", "resume_id", id, "err", err)
		fail()
		return nil, apperr.BadRequest("Could not extract text from this PDF. Please upload a text-based (not scanned/image) PDF.")
	}

	req := aiclient.ResumeRequest{ResumeText: text}
	if in.TargetTierID != "" {
		if t, err := s.tiers.Weights(ctx, s.DB, in.TargetTierID); err == nil && t != nil {
			req.TargetCompany = t.CompanyName
		}
	}
	analysis, err := s.AI.AnalyzeResume(ctx, req)
	if err == nil {
		err = s.repo.MarkAnalyzed(ctx, s.DB, id, analysis)
	}
	if err != nil {
		s.Log.Error("resume analysis failed", "resume_id", id, "err", err)
		fail()
		return nil, apperr.BadGateway("Resume analysis service is currently unavailable. Please try again shortly.").WithCause(err)
	}

	uid := in.UserID
	s.BG.Go(ctx, "resume-badges", func(ctx context.Context) error { return s.Badges.CheckResume(ctx, uid, analysis.ATSScore) })
	s.BG.Go(ctx, "resume-readiness", func(ctx context.Context) error {
		return s.Readiness.RecomputeAll(ctx, uid, readiness.ResumeUploaded)
	})
	if in.TargetTierID != "" { // HLD Module 4: roadmap regenerates after every analysis
		tier, gaps := in.TargetTierID, analysis.KeywordGaps
		s.BG.Go(ctx, "resume-roadmap", func(ctx context.Context) error {
			return s.Roadmaps.GenerateForUser(ctx, uid, tier, gaps, 8, "")
		})
	}
	return &UploadResult{id, "analyzed", analysis.ATSScore, analysis.SkillsPresent, analysis.SkillsMissing, analysis.KeywordGaps, analysis.Summary}, nil
}

// ---------- http ----------

type Handler struct {
	svc      *Service
	maxBytes int64
}

func NewHandler(s *Service, maxBytes int64) *Handler { return &Handler{s, maxBytes} }

func (h *Handler) Upload(w http.ResponseWriter, r *http.Request) error {
	// Cap the whole request a little above the file limit to leave room for multipart overhead.
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBytes+(1<<20))
	// #nosec G120 -- Request body is bounded by MaxBytesReader above.
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return apperr.New(http.StatusRequestEntityTooLarge, "Uploaded file is too large")
		}
		return apperr.BadRequest("No file uploaded (expected multipart field \"resume\")")
	}
	if r.MultipartForm != nil {
		defer func() {
			_ = r.MultipartForm.RemoveAll()
		}()
	}

	file, hdr, err := r.FormFile("resume")
	if err != nil {
		return apperr.BadRequest("No file uploaded (expected multipart field \"resume\")")
	}
	defer func() {
		_ = file.Close()
	}()
	if hdr.Header.Get("Content-Type") != "application/pdf" {
		return apperr.New(http.StatusUnsupportedMediaType, "Only PDF files are accepted")
	}
	if hdr.Size > h.maxBytes {
		return apperr.New(http.StatusRequestEntityTooLarge, "Uploaded file is too large")
	}
	data, err := readAll(file, h.maxBytes)
	if err != nil {
		return err
	}

	// This body field was never validated in the original (the schema existed but was not wired).
	tier := r.FormValue("target_company_tier_id")
	v := validate.New()
	if tier != "" {
		v.OptUUID("target_company_tier_id", &tier)
	}
	if err := v.Err(); err != nil {
		return err
	}

	res, err := h.svc.Upload(r.Context(), UploadInput{UserID: auth.MustPrincipal(r.Context()).ID, FileName: hdr.Filename, TargetTierID: tier, Data: data})
	if err != nil {
		return err
	}
	httpx.Created(w, res)
	return nil
}

func readAll(f multipart.File, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, apperr.BadRequest("Could not read uploaded file")
	}
	if int64(len(b)) > max {
		return nil, apperr.New(http.StatusRequestEntityTooLarge, "Uploaded file is too large")
	}
	return b, nil
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.svc.repo.List(r.Context(), h.svc.DB, r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"resumes": rows})
	return nil
}
