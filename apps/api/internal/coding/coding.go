// Package coding judges code submissions through Judge0 and stores results.
package coding

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/badge"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/judge0"
	"github.com/abhyx/abhyx/apps/api/internal/mocktest"
	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/background"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
	"github.com/abhyx/abhyx/apps/api/internal/question"
	"github.com/abhyx/abhyx/apps/api/internal/readiness"
	"github.com/abhyx/abhyx/apps/api/internal/streak"
)

var languages = []string{"python", "javascript", "java", "cpp", "sql"}

// ---------- models ----------

type judgeable struct {
	TestCases         json.RawMessage `db:"test_cases"`
	TimeLimitMS       int32           `db:"time_limit_ms"`
	MemoryLimitKB     int32           `db:"memory_limit_kb"`
	Judge0LanguageIDs []int32         `db:"judge0_language_ids"`
}

type testCase struct {
	Input    string `json:"input"`
	Expected string `json:"expected"`
}

// Submission is the full stored row (includes the source code, so access is owner/admin only).
type Submission struct {
	ID                  string    `db:"id" json:"id"`
	AssessmentAttemptID *string   `db:"assessment_attempt_id" json:"assessment_attempt_id"`
	UserID              string    `db:"user_id" json:"user_id"`
	QuestionID          string    `db:"question_id" json:"question_id"`
	Language            string    `db:"language" json:"language"`
	SourceCode          string    `db:"source_code" json:"source_code"`
	Judge0Token         *string   `db:"judge0_token" json:"judge0_token"`
	Status              string    `db:"status" json:"status"`
	RuntimeMS           *int32    `db:"runtime_ms" json:"runtime_ms"`
	MemoryKB            *int32    `db:"memory_kb" json:"memory_kb"`
	TestCasesPassed     *int16    `db:"test_cases_passed" json:"test_cases_passed"`
	TestCasesTotal      *int16    `db:"test_cases_total" json:"test_cases_total"`
	SubmittedAt         time.Time `db:"submitted_at" json:"submitted_at"`
}

type SubmissionSummary struct {
	ID              string    `db:"id" json:"id"`
	QuestionID      string    `db:"question_id" json:"question_id"`
	Title           string    `db:"title" json:"title"`
	Language        string    `db:"language" json:"language"`
	Status          string    `db:"status" json:"status"`
	RuntimeMS       *int32    `db:"runtime_ms" json:"runtime_ms"`
	MemoryKB        *int32    `db:"memory_kb" json:"memory_kb"`
	TestCasesPassed *int16    `db:"test_cases_passed" json:"test_cases_passed"`
	TestCasesTotal  *int16    `db:"test_cases_total" json:"test_cases_total"`
	SubmittedAt     time.Time `db:"submitted_at" json:"submitted_at"`
}

type Result struct {
	SubmissionID    string `json:"submission_id"`
	Status          string `json:"status"`
	TestCasesPassed int    `json:"test_cases_passed"`
	TestCasesTotal  int    `json:"test_cases_total"`
	RuntimeMS       *int   `json:"runtime_ms"`
	MemoryKB        *int   `json:"memory_kb"`
}

// ---------- repository ----------

type repository interface {
	ForJudging(ctx context.Context, q db.Querier, id string) (*judgeable, error)
	InsertAttempt(ctx context.Context, q db.Querier, userID, questionID, mockTestID string, correct bool, timeTaken *int, hints int) (string, error)
	InsertSubmission(ctx context.Context, q db.Querier, s newSubmission) (string, error)
	Get(ctx context.Context, q db.Querier, id string) (*Submission, error)
	List(ctx context.Context, q db.Querier, userID string, limit int) ([]SubmissionSummary, error)
}

type newSubmission struct {
	AttemptID, UserID, QuestionID, Language, SourceCode, Status string
	Token                                                       *string
	RuntimeMS, MemoryKB                                         *int
	Passed, Total                                               int
}

type pgRepository struct{}

func (pgRepository) ForJudging(ctx context.Context, q db.Querier, id string) (*judgeable, error) {
	return db.One[judgeable](ctx, q, `
		SELECT cpd.test_cases, cpd.time_limit_ms, cpd.memory_limit_kb, cpd.judge0_language_ids
		FROM questions q JOIN coding_problem_details cpd ON cpd.question_id = q.id
		WHERE q.id = $1 AND q.is_active AND q.type = 'coding'`, id)
}

func (pgRepository) InsertAttempt(ctx context.Context, q db.Querier, userID, questionID, mockTestID string, correct bool, timeTaken *int, hints int) (string, error) {
	var mock any
	typ := "coding"
	if mockTestID != "" {
		mock, typ = mockTestID, "mock_test"
	}
	id, _, err := db.Scalar[string](ctx, q, `
		INSERT INTO assessment_attempts (user_id, question_id, mock_test_id, attempt_type, answer, time_taken_seconds, is_correct, hints_used)
		VALUES ($1,$2,$3,$4::attempt_type,'{}'::jsonb,$5,$6,$7) RETURNING id::text`,
		userID, questionID, mock, typ, timeTaken, correct, hints)
	return id, err
}

func (pgRepository) InsertSubmission(ctx context.Context, q db.Querier, s newSubmission) (string, error) {
	id, _, err := db.Scalar[string](ctx, q, `
		INSERT INTO code_submissions
		  (assessment_attempt_id, user_id, question_id, language, source_code, judge0_token, status, runtime_ms, memory_kb, test_cases_passed, test_cases_total)
		VALUES ($1,$2,$3,$4,$5,$6,$7::submission_status,$8,$9,$10,$11) RETURNING id::text`,
		s.AttemptID, s.UserID, s.QuestionID, s.Language, s.SourceCode, s.Token, s.Status, s.RuntimeMS, s.MemoryKB, s.Passed, s.Total)
	return id, err
}

func (pgRepository) Get(ctx context.Context, q db.Querier, id string) (*Submission, error) {
	return db.One[Submission](ctx, q, `
		SELECT id, assessment_attempt_id, user_id, question_id, language, source_code, judge0_token,
		       status::text AS status, runtime_ms, memory_kb, test_cases_passed, test_cases_total, submitted_at
		FROM code_submissions WHERE id = $1`, id)
}

func (pgRepository) List(ctx context.Context, q db.Querier, userID string, limit int) ([]SubmissionSummary, error) {
	return db.Select[SubmissionSummary](ctx, q, `
		SELECT cs.id, cs.question_id, q.title, cs.language, cs.status::text AS status, cs.runtime_ms, cs.memory_kb,
		       cs.test_cases_passed, cs.test_cases_total, cs.submitted_at
		FROM code_submissions cs JOIN questions q ON q.id = cs.question_id
		WHERE cs.user_id = $1 ORDER BY cs.submitted_at DESC LIMIT $2`, userID, limit)
}

// ---------- service ----------

type problemReader interface {
	Get(ctx context.Context, id string, includeAnswer, includeInactive bool) (any, error)
}

type Deps struct {
	DB        db.DB
	Judge     judge0.Runner
	Streak    streak.Recorder
	Badges    badge.Checker
	Readiness readiness.Recomputer
	Questions problemReader
	BG        background.Runner
	MockGuard func(ctx context.Context, q db.Querier, mockTestID, userID string) error
}

type Service struct {
	Deps
	repo repository
}

func NewService(d Deps) *Service {
	if d.MockGuard == nil {
		d.MockGuard = mocktest.EnsureUsable
	}
	return &Service{Deps: d, repo: pgRepository{}}
}

type SubmitInput struct {
	UserID, QuestionID, Language, SourceCode, MockTestID string
	TimeTaken                                            *int
	HintsUsed                                            int
}

// overall picks the verdict for a multi-test-case run. "Accepted" is only
// possible when every case passed; if some failed but no case reported a
// worse status (e.g. Judge0 returned an unrecognised one), the run is a
// runtime_error rather than a bogus acceptance.
func overall(passed, total int, worst judge0.Status) judge0.Status {
	if passed == total {
		return judge0.Accepted
	}
	if worst == judge0.Accepted || worst == judge0.Pending {
		return judge0.RuntimeError
	}
	return worst
}

func (s *Service) Submit(ctx context.Context, in SubmitInput) (*Result, error) {
	q, err := s.repo.ForJudging(ctx, s.DB, in.QuestionID)
	if err != nil {
		return nil, err
	}
	if q == nil {
		return nil, apperr.NotFound("Coding question not found")
	}
	langID, ok := judge0.LanguageIDs[in.Language]
	if !ok {
		return nil, apperr.BadRequest("Unsupported language: " + in.Language)
	}
	if len(q.Judge0LanguageIDs) > 0 {
		allowed := false
		for _, id := range q.Judge0LanguageIDs {
			if int(id) == langID {
				allowed = true
			}
		}
		if !allowed {
			return nil, apperr.BadRequest(fmt.Sprintf("This question does not accept submissions in %s", in.Language))
		}
	}
	var cases []testCase
	if err := json.Unmarshal(q.TestCases, &cases); err != nil || len(cases) == 0 {
		return nil, apperr.Internal("Question has no test cases configured")
	}
	if in.MockTestID != "" {
		if err := s.MockGuard(ctx, s.DB, in.MockTestID, in.UserID); err != nil {
			return nil, err
		}
	}

	passed := 0
	worst := judge0.Accepted
	var lastToken *string
	var maxRuntime, maxMem *int
	for _, tc := range cases {
		token, err := s.Judge.Create(ctx, judge0.CreateParams{
			LanguageID: langID, SourceCode: in.SourceCode, Stdin: tc.Input, ExpectedOutput: tc.Expected,
			TimeLimitSecs: float64(q.TimeLimitMS) / 1000, MemoryLimitKB: int(q.MemoryLimitKB),
		})
		if err != nil {
			return nil, err
		}
		t := token
		lastToken = &t
		res, err := s.Judge.PollUntilDone(ctx, token)
		if err != nil {
			return nil, err
		}
		if res.Time != nil {
			ms := int(math.Round(*res.Time * 1000))
			if maxRuntime == nil || ms > *maxRuntime {
				maxRuntime = &ms
			}
		}
		if res.MemoryKB != nil && *res.MemoryKB > 0 && (maxMem == nil || *res.MemoryKB > *maxMem) {
			m := *res.MemoryKB
			maxMem = &m
		}
		if res.Status == judge0.Accepted {
			passed++
		}
		if judge0.Severity[res.Status] < judge0.Severity[worst] {
			worst = res.Status
		}
		if res.Status == judge0.CompileError {
			break // every remaining case would fail identically
		}
	}
	status := overall(passed, len(cases), worst)
	correct := status == judge0.Accepted

	var submissionID string
	if err := s.DB.WithTx(ctx, func(tx db.Querier) error {
		attemptID, err := s.repo.InsertAttempt(ctx, tx, in.UserID, in.QuestionID, in.MockTestID, correct, in.TimeTaken, in.HintsUsed)
		if err != nil {
			return err
		}
		if submissionID, err = s.repo.InsertSubmission(ctx, tx, newSubmission{
			AttemptID: attemptID, UserID: in.UserID, QuestionID: in.QuestionID, Language: in.Language, SourceCode: in.SourceCode,
			Token: lastToken, Status: string(status), RuntimeMS: maxRuntime, MemoryKB: maxMem, Passed: passed, Total: len(cases),
		}); err != nil {
			return err
		}
		return s.Streak.Record(ctx, tx, in.UserID)
	}); err != nil {
		return nil, err
	}

	uid := in.UserID
	s.BG.Go(ctx, "coding-badges", func(ctx context.Context) error {
		if err := s.Badges.CheckCoding(ctx, uid); err != nil {
			return err
		}
		return s.Badges.CheckStreak(ctx, uid)
	})
	s.BG.Go(ctx, "coding-readiness", func(ctx context.Context) error {
		return s.Readiness.RecomputeAll(ctx, uid, readiness.AssessmentBatch)
	})
	return &Result{submissionID, string(status), passed, len(cases), maxRuntime, maxMem}, nil
}

func (s *Service) Get(ctx context.Context, p auth.Principal, id string) (*Submission, error) {
	sub, err := s.repo.Get(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	if sub == nil {
		return nil, apperr.NotFound("Submission not found")
	}
	// The row contains the student's source code: owner or admin only.
	if err := auth.EnsureOwnerOrAdmin(p, sub.UserID); err != nil {
		return nil, err
	}
	return sub, nil
}

// ---------- http ----------

type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

type submitRequest struct {
	QuestionID string  `json:"question_id"`
	Language   string  `json:"language"`
	SourceCode string  `json:"source_code"`
	TimeTaken  *int    `json:"time_taken_seconds"`
	HintsUsed  *int    `json:"hints_used"`
	MockTestID *string `json:"mock_test_id"`
}

func (r *submitRequest) Validate() error {
	v := validate.New()
	v.UUID("question_id", r.QuestionID)
	v.OneOf("language", r.Language, languages...)
	v.StringLen("source_code", r.SourceCode, 1, 0)
	if r.TimeTaken != nil && *r.TimeTaken <= 0 {
		v.Add("time_taken_seconds", "Too small: expected number to be >0")
	}
	if r.HintsUsed != nil && *r.HintsUsed < 0 {
		v.Add("hints_used", "Too small: expected number to be >=0")
	}
	v.OptUUID("mock_test_id", r.MockTestID)
	return v.Err()
}

func (h *Handler) Problem(w http.ResponseWriter, r *http.Request) error {
	v, err := h.svc.Questions.Get(r.Context(), r.PathValue("questionId"), false, false)
	if err != nil {
		return err
	}
	if _, isCoding := v.(*question.CodingView); !isCoding {
		return apperr.NotFound("Coding problem not found")
	}
	httpx.OK(w, map[string]any{"question": v})
	return nil
}

func (h *Handler) Submit(w http.ResponseWriter, r *http.Request) error {
	var req submitRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in := SubmitInput{UserID: auth.MustPrincipal(r.Context()).ID, QuestionID: req.QuestionID, Language: req.Language,
		SourceCode: req.SourceCode, TimeTaken: req.TimeTaken}
	if req.HintsUsed != nil {
		in.HintsUsed = *req.HintsUsed
	}
	if req.MockTestID != nil {
		in.MockTestID = *req.MockTestID
	}
	res, err := h.svc.Submit(r.Context(), in)
	if err != nil {
		return err
	}
	httpx.Created(w, res)
	return nil
}

func (h *Handler) GetSubmission(w http.ResponseWriter, r *http.Request) error {
	sub, err := h.svc.Get(r.Context(), auth.MustPrincipal(r.Context()), r.PathValue("submissionId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"submission": sub})
	return nil
}

func (h *Handler) ListSubmissions(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.svc.repo.List(r.Context(), h.svc.DB, r.PathValue("userId"), 20)
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"submissions": rows})
	return nil
}
