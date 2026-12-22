// Package roadmap generates and tracks personalised study roadmaps.
package roadmap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/company"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/aiclient"
	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/cache"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
	"github.com/abhyx/abhyx/apps/api/internal/skillmap"
)

type Roadmap struct {
	ID              string    `db:"id" json:"id"`
	UserID          string    `db:"user_id" json:"user_id"`
	TargetCompanyID *string   `db:"target_company_id" json:"target_company_id"`
	TargetDate      *string   `db:"target_date" json:"target_date"`
	Status          string    `db:"status" json:"status"`
	GeneratedAt     time.Time `db:"generated_at" json:"generated_at"`
	TierName        *string   `db:"tier_name" json:"tier_name"`
	CompanyName     *string   `db:"company_name" json:"company_name"`
}

type Phase struct {
	ID          string   `db:"id" json:"id"`
	PhaseNumber int16    `db:"phase_number" json:"phase_number"`
	Title       string   `db:"title" json:"title"`
	Status      string   `db:"status" json:"status"`
	Topics      []string `db:"topics" json:"topics"`
}

// Detail is a roadmap with its phases.
type Detail struct {
	Roadmap
	Phases []Phase `json:"phases"`
}

type phaseRow struct {
	ID        string `db:"id"`
	RoadmapID string `db:"roadmap_id"`
	Status    string `db:"status"`
}

type newPhase struct {
	Number   int
	Title    string
	TopicIDs []string
}

type repository interface {
	TopicIDsByName(ctx context.Context, q db.Querier, lowerNames []string) (map[string]string, error)
	Create(ctx context.Context, tx db.Querier, userID, tierID, targetDate string, phases []newPhase) error
	Active(ctx context.Context, q db.Querier, userID string) (*Roadmap, error)
	LockActive(ctx context.Context, tx db.Querier, userID string) (string, error)
	Phases(ctx context.Context, q db.Querier, roadmapID string) ([]Phase, error)
	Phase(ctx context.Context, q db.Querier, id string) (*phaseRow, error)
	CompletePhase(ctx context.Context, tx db.Querier, roadmapID, phaseID string) (remaining int64, err error)
}

type pgRepository struct{}

func (pgRepository) TopicIDsByName(ctx context.Context, q db.Querier, names []string) (map[string]string, error) {
	out := map[string]string{}
	if len(names) == 0 {
		return out, nil
	}
	// Exact, case-insensitive match. (The original used ILIKE ANY, so '%'/'_' in AI-produced names acted as wildcards.)
	rows, err := db.Select[struct {
		ID   string `db:"id"`
		Name string `db:"name"`
	}](ctx, q, `SELECT id::text AS id, name FROM topics WHERE lower(name) = ANY($1::text[]) ORDER BY name`, names)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		k := strings.ToLower(r.Name)
		if _, dup := out[k]; !dup {
			out[k] = r.ID
		}
	}
	return out, nil
}

func (pgRepository) Create(ctx context.Context, tx db.Querier, userID, tierID, targetDate string, phases []newPhase) error {
	if _, err := tx.Exec(ctx, `UPDATE roadmaps SET status='abandoned' WHERE user_id=$1 AND status='active'`, userID); err != nil {
		return err
	}
	var date any
	if targetDate != "" {
		date = targetDate
	}
	rid, _, err := db.Scalar[string](ctx, tx,
		`INSERT INTO roadmaps (user_id, target_company_id, target_date, status) VALUES ($1,$2,$3::date,'active') RETURNING id::text`, userID, tierID, date)
	if err != nil {
		return err
	}
	for i, p := range phases {
		status := "pending"
		if i == 0 {
			status = "active"
		}
		pid, _, err := db.Scalar[string](ctx, tx,
			`INSERT INTO roadmap_phases (roadmap_id, phase_number, title, status) VALUES ($1,$2,$3,$4::roadmap_phase_status) RETURNING id::text`,
			rid, p.Number, p.Title, status)
		if err != nil {
			return err
		}
		for _, t := range p.TopicIDs {
			if _, err := tx.Exec(ctx, `INSERT INTO roadmap_phase_topics (roadmap_phase_id, topic_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, pid, t); err != nil {
				return err
			}
		}
	}
	return nil
}

func (pgRepository) Active(ctx context.Context, q db.Querier, userID string) (*Roadmap, error) {
	return db.One[Roadmap](ctx, q, `
		SELECT r.id, r.user_id, r.target_company_id, r.target_date::text AS target_date, r.status::text AS status, r.generated_at,
		       ct.tier_name, c.name AS company_name
		FROM roadmaps r
		LEFT JOIN company_tiers ct ON ct.id = r.target_company_id
		LEFT JOIN companies c ON c.id = ct.company_id
		WHERE r.user_id = $1 AND r.status = 'active'`, userID)
}

func (pgRepository) LockActive(ctx context.Context, tx db.Querier, userID string) (string, error) {
	id, _, err := db.Scalar[string](ctx, tx, `SELECT id::text FROM roadmaps WHERE user_id=$1 AND status='active' FOR UPDATE`, userID)
	return id, err
}

func (pgRepository) Phases(ctx context.Context, q db.Querier, roadmapID string) ([]Phase, error) {
	return db.Select[Phase](ctx, q, `
		SELECT rp.id, rp.phase_number, rp.title, rp.status::text AS status,
		       COALESCE(ARRAY_AGG(t.name ORDER BY t.name) FILTER (WHERE t.name IS NOT NULL), '{}') AS topics
		FROM roadmap_phases rp
		LEFT JOIN roadmap_phase_topics rpt ON rpt.roadmap_phase_id = rp.id
		LEFT JOIN topics t ON t.id = rpt.topic_id
		WHERE rp.roadmap_id = $1 GROUP BY rp.id ORDER BY rp.phase_number`, roadmapID)
}

func (pgRepository) Phase(ctx context.Context, q db.Querier, id string) (*phaseRow, error) {
	return db.One[phaseRow](ctx, q, `SELECT id, roadmap_id, status::text AS status FROM roadmap_phases WHERE id = $1`, id)
}

func (pgRepository) CompletePhase(ctx context.Context, tx db.Querier, roadmapID, phaseID string) (int64, error) {
	if _, err := tx.Exec(ctx, `UPDATE roadmap_phases SET status='completed' WHERE id=$1`, phaseID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE roadmap_phases SET status='active'
		WHERE id = (SELECT id FROM roadmap_phases WHERE roadmap_id=$1 AND status='pending' ORDER BY phase_number LIMIT 1)`, roadmapID); err != nil {
		return 0, err
	}
	n, _, err := db.Scalar[int64](ctx, tx, `SELECT COUNT(*) FROM roadmap_phases WHERE roadmap_id=$1 AND status <> 'completed'`, roadmapID)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		_, err = tx.Exec(ctx, `UPDATE roadmaps SET status='completed' WHERE id=$1`, roadmapID)
	}
	return n, err
}

// ---------- service ----------

type generator interface {
	GenerateRoadmap(ctx context.Context, in aiclient.RoadmapRequest) (*aiclient.Roadmap, error)
}

type tierReader interface {
	Weights(ctx context.Context, q db.Querier, id string) (*company.TierWeights, error)
}

type weakTopics interface {
	WeakTopicNames(ctx context.Context, q db.Querier, userID string) ([]string, error)
}

type Service struct {
	db    db.DB
	repo  repository
	tiers tierReader
	weak  weakTopics
	ai    generator
	cache cache.Cache
	ttl   time.Duration
}

func NewService(d db.DB, ai generator, c cache.Cache, ttl time.Duration) *Service {
	return &Service{db: d, repo: pgRepository{}, tiers: company.Repository{}, weak: skillmap.Repository{}, ai: ai, cache: c, ttl: ttl}
}

// cacheKey includes every input that shapes the AI output. The original keyed only on
// (user, tier), so changing weeks_available or the resume gaps silently returned a stale roadmap.
func cacheKey(userID, tierID string, weeks int, weak, gaps []string) string {
	w, g := append([]string{}, weak...), append([]string{}, gaps...)
	sort.Strings(w)
	sort.Strings(g)
	raw, _ := json.Marshal([]any{weeks, w, g})
	sum := sha256.Sum256(raw)
	return cache.Key(cache.Roadmap, userID, tierID, hex.EncodeToString(sum[:8]))
}

// Generate creates (replacing any active one) the user's roadmap and returns it.
func (s *Service) Generate(ctx context.Context, userID, tierID string, resumeGaps []string, weeks int, targetDate string) (*Detail, error) {
	tier, err := s.tiers.Weights(ctx, s.db, tierID)
	if err != nil {
		return nil, err
	}
	if tier == nil {
		return nil, apperr.NotFound("Company tier not found")
	}
	weak, err := s.weak.WeakTopicNames(ctx, s.db, userID)
	if err != nil {
		return nil, err
	}
	if resumeGaps == nil {
		resumeGaps = []string{}
	}

	key := cacheKey(userID, tierID, weeks, weak, resumeGaps)
	var plan aiclient.Roadmap
	found, err := s.cache.Get(ctx, key, &plan)
	if err != nil {
		return nil, err
	}
	if !found || len(plan.Phases) == 0 {
		res, err := s.ai.GenerateRoadmap(ctx, aiclient.RoadmapRequest{WeakTopics: weak, TargetCompany: tier.CompanyName, WeeksAvailable: weeks, ResumeGaps: resumeGaps})
		if err != nil {
			return nil, err
		}
		plan = *res
		if err := s.cache.Set(ctx, key, cache.Roadmap, plan, s.ttl, userID); err != nil {
			return nil, err
		}
	}

	sort.SliceStable(plan.Phases, func(i, j int) bool { return plan.Phases[i].PhaseNumber < plan.Phases[j].PhaseNumber })
	var lower []string
	for _, p := range plan.Phases {
		for _, t := range p.Topics {
			lower = append(lower, strings.ToLower(t))
		}
	}
	ids, err := s.repo.TopicIDsByName(ctx, s.db, lower)
	if err != nil {
		return nil, err
	}
	phases := make([]newPhase, len(plan.Phases))
	for i, p := range plan.Phases {
		np := newPhase{Number: i + 1, Title: p.Title} // renumbered: AI duplicates/gaps would violate UNIQUE(roadmap_id, phase_number) or leave no phase "1" to activate
		for _, t := range p.Topics {
			if id, ok := ids[strings.ToLower(t)]; ok {
				np.TopicIDs = append(np.TopicIDs, id)
			}
		}
		phases[i] = np
	}
	if err := s.db.WithTx(ctx, func(tx db.Querier) error { return s.repo.Create(ctx, tx, userID, tierID, targetDate, phases) }); err != nil {
		return nil, err
	}
	return s.Active(ctx, userID)
}

// GenerateForUser adapts Generate to the resume package's interface.
func (s *Service) GenerateForUser(ctx context.Context, userID, tierID string, gaps []string, weeks int, targetDate string) error {
	_, err := s.Generate(ctx, userID, tierID, gaps, weeks, targetDate)
	return err
}

// Active returns the active roadmap with phases, or nil if none.
func (s *Service) Active(ctx context.Context, userID string) (*Detail, error) {
	r, err := s.repo.Active(ctx, s.db, userID)
	if err != nil || r == nil {
		return nil, err
	}
	ph, err := s.repo.Phases(ctx, s.db, r.ID)
	if err != nil {
		return nil, err
	}
	return &Detail{*r, ph}, nil
}

// CompletePhase marks the ACTIVE phase done and advances the roadmap. Out-of-order
// completion (a pending phase) is rejected: the original allowed it, leaving two
// phases "active" and the roadmap able to complete without the earlier phases.
func (s *Service) CompletePhase(ctx context.Context, userID, phaseID string) (*Detail, error) {
	err := s.db.WithTx(ctx, func(tx db.Querier) error {
		rid, err := s.repo.LockActive(ctx, tx, userID)
		if err != nil {
			return err
		}
		ph, err := s.repo.Phase(ctx, tx, phaseID)
		if err != nil {
			return err
		}
		if ph == nil {
			return apperr.NotFound("Roadmap phase not found")
		}
		if rid == "" || rid != ph.RoadmapID {
			return apperr.Forbidden("This phase does not belong to your active roadmap")
		}
		if ph.Status != "active" {
			return apperr.Conflict("Only the active phase can be completed")
		}
		_, err = s.repo.CompletePhase(ctx, tx, rid, phaseID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Active(ctx, userID)
}

// ---------- http ----------

type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

type generateRequest struct {
	CompanyTierID string  `json:"company_tier_id"`
	Weeks         *int    `json:"weeks_available"`
	TargetDate    *string `json:"target_date"`
}

func (r *generateRequest) Validate() error {
	v := validate.New()
	v.UUID("company_tier_id", r.CompanyTierID)
	if r.Weeks != nil {
		v.IntRange("weeks_available", *r.Weeks, 1, 52)
	}
	if r.TargetDate != nil {
		// zod accepted any string, which Postgres then rejected as a 400 "Malformed" error.
		if _, err := time.Parse("2006-01-02", *r.TargetDate); err != nil {
			v.Add("target_date", "Invalid date: expected YYYY-MM-DD")
		}
	}
	return v.Err()
}

func (h *Handler) Generate(w http.ResponseWriter, r *http.Request) error {
	var req generateRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	weeks, date := 8, ""
	if req.Weeks != nil {
		weeks = *req.Weeks
	}
	if req.TargetDate != nil {
		date = *req.TargetDate
	}
	d, err := h.svc.Generate(r.Context(), auth.MustPrincipal(r.Context()).ID, req.CompanyTierID, nil, weeks, date)
	if err != nil {
		return err
	}
	httpx.Created(w, map[string]any{"roadmap": d})
	return nil
}

func (h *Handler) Active(w http.ResponseWriter, r *http.Request) error {
	d, err := h.svc.Active(r.Context(), r.PathValue("userId"))
	if err != nil {
		return err
	}
	if d == nil {
		return apperr.NotFound("No active roadmap for this user")
	}
	httpx.OK(w, map[string]any{"roadmap": d})
	return nil
}

func (h *Handler) CompletePhase(w http.ResponseWriter, r *http.Request) error {
	d, err := h.svc.CompletePhase(r.Context(), r.PathValue("userId"), r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"roadmap": d})
	return nil
}
