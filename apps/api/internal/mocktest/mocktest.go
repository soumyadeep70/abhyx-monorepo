// Package mocktest builds and scores timed mock tests. It also exports the
// guard other features use before attaching attempts to a mock test.
package mocktest

import (
	"context"
	"net/http"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/badge"
	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/background"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
	"github.com/abhyx/abhyx/apps/api/internal/readiness"
)

type MockTest struct {
	ID              string     `db:"id" json:"id"`
	UserID          string     `db:"user_id" json:"user_id"`
	TargetCompanyID *string    `db:"target_company_id" json:"target_company_id"`
	Status          string     `db:"status" json:"status"`
	TotalScore      *float64   `db:"total_score" json:"total_score"`
	StartedAt       time.Time  `db:"started_at" json:"started_at"`
	CompletedAt     *time.Time `db:"completed_at" json:"completed_at"`
	TierName        *string    `db:"tier_name" json:"tier_name"`
	CompanyName     *string    `db:"company_name" json:"company_name"`
}

type ListItem struct {
	ID          string     `db:"id" json:"id"`
	Status      string     `db:"status" json:"status"`
	TotalScore  *float64   `db:"total_score" json:"total_score"`
	StartedAt   time.Time  `db:"started_at" json:"started_at"`
	CompletedAt *time.Time `db:"completed_at" json:"completed_at"`
	TierName    *string    `db:"tier_name" json:"tier_name"`
	CompanyName *string    `db:"company_name" json:"company_name"`
}

type Question struct {
	OrderIndex int16  `db:"order_index" json:"order_index"`
	QuestionID string `db:"question_id" json:"question_id"`
	Type       string `db:"type" json:"type"`
	Title      string `db:"title" json:"title"`
	Difficulty string `db:"difficulty" json:"difficulty"`
	TopicName  string `db:"topic_name" json:"topic_name"`
}

type created struct {
	ID        string    `db:"id"`
	StartedAt time.Time `db:"started_at"`
}

// ---------- guard ----------

// EnsureUsable verifies a mock test exists, belongs to userID and is still in
// progress. Attempts and code submissions must call it before referencing a
// mock_test_id (the original accepted any id, so a student could write
// attempts into someone else's — or an already-finished — test).
func EnsureUsable(ctx context.Context, q db.Querier, mockTestID, userID string) error {
	ref, err := db.One[struct {
		UserID string `db:"user_id"`
		Status string `db:"status"`
	}](ctx, q, `SELECT user_id, status::text AS status FROM mock_tests WHERE id = $1`, mockTestID)
	if err != nil {
		return err
	}
	if ref == nil {
		return apperr.NotFound("Mock test not found")
	}
	if ref.UserID != userID {
		return apperr.Forbidden("Cannot access another user's resource")
	}
	if ref.Status != "in_progress" {
		return apperr.Conflict("Mock test is not in progress")
	}
	return nil
}

// ---------- repository ----------

type repository interface {
	Create(ctx context.Context, tx db.Querier, userID, tierID string, aptitude, coding int) (*created, int, error)
	Get(ctx context.Context, q db.Querier, id string) (*MockTest, error)
	Questions(ctx context.Context, q db.Querier, id string) ([]Question, error)
	Score(ctx context.Context, q db.Querier, id string) (float64, error)
	Complete(ctx context.Context, q db.Querier, id string, score float64) (bool, error)
	Abandon(ctx context.Context, q db.Querier, id string) (bool, error)
	List(ctx context.Context, q db.Querier, userID string) ([]ListItem, error)
}

type pgRepository struct{}

func (pgRepository) Create(ctx context.Context, tx db.Querier, userID, tierID string, aptitude, coding int) (*created, int, error) {
	c, err := db.One[created](ctx, tx,
		`INSERT INTO mock_tests (user_id, target_company_id, status) VALUES ($1,$2,'in_progress') RETURNING id, started_at`, userID, tierID)
	if err != nil {
		return nil, 0, err
	}
	var ids []string
	for _, p := range []struct {
		typ   string
		count int
	}{{"aptitude", aptitude}, {"coding", coding}} {
		if p.count == 0 {
			continue
		}
		got, err := db.Strings(ctx, tx, `SELECT id::text FROM questions WHERE type::text = $1 AND is_active ORDER BY random() LIMIT $2`, p.typ, p.count)
		if err != nil {
			return nil, 0, err
		}
		ids = append(ids, got...)
	}
	for i, id := range ids {
		if _, err := tx.Exec(ctx, `INSERT INTO mock_test_questions (mock_test_id, question_id, order_index) VALUES ($1,$2,$3)`, c.ID, id, i+1); err != nil {
			return nil, 0, err
		}
	}
	return c, len(ids), nil
}

func (pgRepository) Get(ctx context.Context, q db.Querier, id string) (*MockTest, error) {
	return db.One[MockTest](ctx, q, `
		SELECT mt.id, mt.user_id, mt.target_company_id, mt.status::text AS status, mt.total_score::float8 AS total_score,
		       mt.started_at, mt.completed_at, ct.tier_name, c.name AS company_name
		FROM mock_tests mt
		LEFT JOIN company_tiers ct ON ct.id = mt.target_company_id
		LEFT JOIN companies c ON c.id = ct.company_id
		WHERE mt.id = $1`, id)
}

func (pgRepository) Questions(ctx context.Context, q db.Querier, id string) ([]Question, error) {
	return db.Select[Question](ctx, q, `
		SELECT mtq.order_index, q.id AS question_id, q.type::text AS type, q.title, q.difficulty::text AS difficulty, t.name AS topic_name
		FROM mock_test_questions mtq
		JOIN questions q ON q.id = mtq.question_id
		JOIN topics t ON t.id = q.topic_id
		WHERE mtq.mock_test_id = $1 ORDER BY mtq.order_index`, id)
}

func (pgRepository) Score(ctx context.Context, q db.Querier, id string) (float64, error) {
	v, _, err := db.Scalar[*float64](ctx, q, `SELECT AVG(is_correct::int)::float8 * 100 FROM assessment_attempts WHERE mock_test_id = $1`, id)
	if err != nil || v == nil {
		return 0, err
	}
	return *v, nil
}

// Complete transitions in_progress → completed atomically (false if it was not in progress).
func (pgRepository) Complete(ctx context.Context, q db.Querier, id string, score float64) (bool, error) {
	tag, err := q.Exec(ctx,
		`UPDATE mock_tests SET status='completed', total_score=$2, completed_at=now() WHERE id=$1 AND status='in_progress'`, id, score)
	return tag.RowsAffected() > 0, err
}

func (pgRepository) Abandon(ctx context.Context, q db.Querier, id string) (bool, error) {
	tag, err := q.Exec(ctx, `UPDATE mock_tests SET status='abandoned', completed_at=now() WHERE id=$1 AND status='in_progress'`, id)
	return tag.RowsAffected() > 0, err
}

func (pgRepository) List(ctx context.Context, q db.Querier, userID string) ([]ListItem, error) {
	return db.Select[ListItem](ctx, q, `
		SELECT mt.id, mt.status::text AS status, mt.total_score::float8 AS total_score, mt.started_at, mt.completed_at,
		       ct.tier_name, c.name AS company_name
		FROM mock_tests mt
		LEFT JOIN company_tiers ct ON ct.id = mt.target_company_id
		LEFT JOIN companies c ON c.id = ct.company_id
		WHERE mt.user_id = $1 ORDER BY mt.started_at DESC`, userID)
}

// ---------- service ----------

type Service struct {
	db        db.DB
	repo      repository
	badges    badge.Checker
	readiness readiness.Recomputer
	bg        background.Runner
}

func NewService(d db.DB, b badge.Checker, r readiness.Recomputer, bg background.Runner) *Service {
	return &Service{db: d, repo: pgRepository{}, badges: b, readiness: r, bg: bg}
}

type StartInput struct {
	UserID, TierID             string
	AptitudeCount, CodingCount int
}

type Started struct {
	ID            string     `json:"id"`
	StartedAt     time.Time  `json:"started_at"`
	QuestionCount int        `json:"question_count"`
	Questions     []Question `json:"questions"`
}

func (s *Service) Start(ctx context.Context, in StartInput) (*Started, error) {
	var out *Started
	err := s.db.WithTx(ctx, func(tx db.Querier) error {
		c, n, err := s.repo.Create(ctx, tx, in.UserID, in.TierID, in.AptitudeCount, in.CodingCount)
		if err != nil {
			return err
		}
		if n == 0 {
			// Returning an error rolls back the empty mock_tests row (the original left it
			// behind as a permanently "in_progress" orphan).
			return apperr.Conflict("No active questions available to build a mock test")
		}
		qs, err := s.repo.Questions(ctx, tx, c.ID)
		if err != nil {
			return err
		}
		out = &Started{c.ID, c.StartedAt, n, qs}
		return nil
	})
	return out, err
}

type Detail struct {
	MockTest
	Questions []Question `json:"questions"`
}

func (s *Service) owned(ctx context.Context, p auth.Principal, id string) (*MockTest, error) {
	t, err := s.repo.Get(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, apperr.NotFound("Mock test not found")
	}
	if err := auth.EnsureOwnerOrAdmin(p, t.UserID); err != nil {
		return nil, err
	}
	return t, nil
}

func (s *Service) Detail(ctx context.Context, p auth.Principal, id string) (*Detail, error) {
	t, err := s.owned(ctx, p, id)
	if err != nil {
		return nil, err
	}
	qs, err := s.repo.Questions(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	return &Detail{*t, qs}, nil
}

type Finished struct {
	ID         string  `json:"id"`
	Status     string  `json:"status"`
	TotalScore float64 `json:"total_score"`
}

func (s *Service) Complete(ctx context.Context, p auth.Principal, id string) (*Finished, error) {
	t, err := s.owned(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if t.Status != "in_progress" {
		return nil, apperr.Conflict("Mock test is not in progress")
	}
	score, err := s.repo.Score(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	ok, err := s.repo.Complete(ctx, s.db, id, score)
	if err != nil {
		return nil, err
	}
	if !ok { // lost a race with a concurrent complete/abandon
		return nil, apperr.Conflict("Mock test is not in progress")
	}
	owner := t.UserID
	s.bg.Go(ctx, "mocktest-badges", func(ctx context.Context) error { return s.badges.CheckMockTest(ctx, owner) })
	s.bg.Go(ctx, "mocktest-readiness", func(ctx context.Context) error {
		return s.readiness.RecomputeAll(ctx, owner, readiness.AssessmentBatch)
	})
	return &Finished{id, "completed", score}, nil
}

func (s *Service) Abandon(ctx context.Context, p auth.Principal, id string) (map[string]string, error) {
	t, err := s.owned(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if t.Status != "in_progress" {
		return nil, apperr.Conflict("Mock test is not in progress")
	}
	if _, err := s.repo.Abandon(ctx, s.db, id); err != nil {
		return nil, err
	}
	return map[string]string{"id": id, "status": "abandoned"}, nil
}

// ---------- http ----------

type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

type startRequest struct {
	CompanyTierID string `json:"company_tier_id"`
	Aptitude      *int   `json:"aptitude_question_count"`
	Coding        *int   `json:"coding_question_count"`
}

func (r *startRequest) Validate() error {
	v := validate.New()
	v.UUID("company_tier_id", r.CompanyTierID)
	if r.Aptitude != nil {
		v.IntRange("aptitude_question_count", *r.Aptitude, 0, 30)
	}
	if r.Coding != nil {
		v.IntRange("coding_question_count", *r.Coding, 0, 10)
	}
	return v.Err()
}

func (h *Handler) Start(w http.ResponseWriter, r *http.Request) error {
	var req startRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in := StartInput{UserID: auth.MustPrincipal(r.Context()).ID, TierID: req.CompanyTierID, AptitudeCount: 10, CodingCount: 2}
	if req.Aptitude != nil {
		in.AptitudeCount = *req.Aptitude
	}
	if req.Coding != nil {
		in.CodingCount = *req.Coding
	}
	out, err := h.svc.Start(r.Context(), in)
	if err != nil {
		return err
	}
	httpx.Created(w, out)
	return nil
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) error {
	d, err := h.svc.Detail(r.Context(), auth.MustPrincipal(r.Context()), r.PathValue("mockTestId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"mock_test": d})
	return nil
}

func (h *Handler) Complete(w http.ResponseWriter, r *http.Request) error {
	out, err := h.svc.Complete(r.Context(), auth.MustPrincipal(r.Context()), r.PathValue("mockTestId"))
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (h *Handler) Abandon(w http.ResponseWriter, r *http.Request) error {
	out, err := h.svc.Abandon(r.Context(), auth.MustPrincipal(r.Context()), r.PathValue("mockTestId"))
	if err != nil {
		return err
	}
	httpx.OK(w, out)
	return nil
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.svc.repo.List(r.Context(), h.svc.db, r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"mock_tests": rows})
	return nil
}
