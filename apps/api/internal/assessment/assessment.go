// Package assessment handles aptitude submissions, the adaptive question
// picker, and per-topic analytics (including the batched AI weak-topic pass).
package assessment

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/badge"
	"github.com/abhyx/abhyx/apps/api/internal/integrations/aiclient"
	"github.com/abhyx/abhyx/apps/api/internal/mocktest"
	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/background"
	"github.com/abhyx/abhyx/apps/api/internal/platform/cache"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
	"github.com/abhyx/abhyx/apps/api/internal/question"
	"github.com/abhyx/abhyx/apps/api/internal/readiness"
	"github.com/abhyx/abhyx/apps/api/internal/skillmap"
	"github.com/abhyx/abhyx/apps/api/internal/streak"
)

// weakTopicBatch: AI weak-topic analysis runs on every Nth attempt (HLD §05 cost control).
const weakTopicBatch = 5

// ---------- models ----------

type AttemptResult struct {
	AttemptID  string `json:"attempt_id"`
	IsCorrect  bool   `json:"is_correct"`
	TopicID    string `json:"topic_id"`
	Difficulty string `json:"difficulty"`
}

type TopicStat struct {
	TopicID   string   `db:"topic_id" json:"topic_id"`
	TopicName string   `db:"topic_name" json:"topic_name"`
	Category  string   `db:"category" json:"category"`
	Attempts  int64    `db:"attempts" json:"attempts"`
	Accuracy  *float64 `db:"accuracy" json:"accuracy"`
	Label     string   `db:"-" json:"label"`
}

type insertedAttempt struct {
	ID         string `db:"id"`
	TopicID    string `db:"topic_id"`
	Difficulty string `db:"difficulty"`
}

// ---------- repository ----------

type repository interface {
	AnswerKey(ctx context.Context, q db.Querier, questionID string) (json.RawMessage, error)
	InsertAttempt(ctx context.Context, q db.Querier, a newAttempt) (*insertedAttempt, error)
	CountAttempts(ctx context.Context, q db.Querier, userID string) (int64, error)
	TopicPerformance(ctx context.Context, q db.Querier, userID string) ([]TopicStat, error)
	PickQuestion(ctx context.Context, q db.Querier, f pickFilter) (string, error)
}

type newAttempt struct {
	UserID, QuestionID, MockTestID, AttemptType string
	Answer                                      json.RawMessage
	TimeTaken                                   *int
	IsCorrect                                   bool
	HintsUsed                                   int
	ErrorType                                   string
}

type pickFilter struct {
	UserID, Category, CompanyTierID string
	TopicIDs, Difficulties          []string
}

type pgRepository struct{}

// AnswerKey returns nil when the question is absent, inactive, or not aptitude.
func (pgRepository) AnswerKey(ctx context.Context, q db.Querier, id string) (json.RawMessage, error) {
	v, ok, err := db.Scalar[[]byte](ctx, q, `
		SELECT d.correct_answer FROM aptitude_question_details d JOIN questions qu ON qu.id = d.question_id
		WHERE d.question_id = $1 AND qu.is_active`, id)
	if err != nil || !ok {
		return nil, err
	}
	return v, nil
}

func (pgRepository) InsertAttempt(ctx context.Context, q db.Querier, a newAttempt) (*insertedAttempt, error) {
	var mock, errType any
	if a.MockTestID != "" {
		mock = a.MockTestID
	}
	if a.ErrorType != "" {
		errType = a.ErrorType
	}
	return db.One[insertedAttempt](ctx, q, `
		INSERT INTO assessment_attempts
		  (user_id, question_id, mock_test_id, attempt_type, answer, time_taken_seconds, is_correct, hints_used, error_type)
		VALUES ($1,$2,$3,$4::attempt_type,$5::jsonb,$6,$7,$8,$9::error_type)
		RETURNING id, topic_id, difficulty::text AS difficulty`,
		a.UserID, a.QuestionID, mock, a.AttemptType, string(a.Answer), a.TimeTaken, a.IsCorrect, a.HintsUsed, errType)
}

func (pgRepository) CountAttempts(ctx context.Context, q db.Querier, userID string) (int64, error) {
	n, _, err := db.Scalar[int64](ctx, q, `SELECT COUNT(*) FROM assessment_attempts WHERE user_id = $1`, userID)
	return n, err
}

func (pgRepository) TopicPerformance(ctx context.Context, q db.Querier, userID string) ([]TopicStat, error) {
	return db.Select[TopicStat](ctx, q, `
		SELECT t.id AS topic_id, t.name AS topic_name, t.category::text AS category,
		       COUNT(*) AS attempts, AVG(aa.is_correct::int)::float8 AS accuracy
		FROM assessment_attempts aa JOIN topics t ON t.id = aa.topic_id
		WHERE aa.user_id = $1 GROUP BY t.id, t.name, t.category ORDER BY t.category, t.name`, userID)
}

// PickQuestion returns one random active question the user has not yet answered correctly.
func (pgRepository) PickQuestion(ctx context.Context, q db.Querier, f pickFilter) (string, error) {
	sql := `SELECT q.id::text FROM questions q `
	args := []any{f.Category, f.UserID}
	if f.CompanyTierID != "" {
		// The API takes a company TIER id; question_companies is keyed by COMPANY id.
		// (The original compared the tier id against company_id, which never matched.)
		args = append(args, f.CompanyTierID)
		sql += `JOIN question_companies qc ON qc.question_id = q.id
		        AND qc.company_id = (SELECT company_id FROM company_tiers WHERE id = $3) `
	}
	sql += `WHERE q.type::text = $1 AND q.is_active
	        AND NOT EXISTS (SELECT 1 FROM assessment_attempts aa WHERE aa.question_id = q.id AND aa.user_id = $2 AND aa.is_correct)`
	if len(f.TopicIDs) > 0 {
		args = append(args, f.TopicIDs)
		sql += ` AND q.topic_id = ANY($` + itoa(len(args)) + `::uuid[])`
	}
	if len(f.Difficulties) > 0 {
		args = append(args, f.Difficulties)
		sql += ` AND q.difficulty::text = ANY($` + itoa(len(args)) + `::text[])`
	}
	sql += ` ORDER BY random() LIMIT 1`
	id, _, err := db.Scalar[string](ctx, q, sql, args...)
	return id, err
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// ---------- service ----------

type weakTopicAI interface {
	AnalyzeWeakTopics(ctx context.Context, perf []aiclient.TopicPerformance) (*aiclient.WeakTopicAnalysis, error)
}

type questionReader interface {
	Get(ctx context.Context, id string, includeAnswer, includeInactive bool) (any, error)
}

type skillStore interface {
	Upsert(ctx context.Context, q db.Querier, userID, topicID string, s skillmap.Status) error
	TopicIDs(ctx context.Context, q db.Querier, userID string, s skillmap.Status, category string) ([]string, error)
}

type Deps struct {
	DB        db.DB
	AI        weakTopicAI
	Cache     cache.Cache
	Streak    streak.Recorder
	Badges    badge.Checker
	Readiness readiness.Recomputer
	Questions questionReader
	BG        background.Runner
	// MockGuard validates a mock_test_id (mocktest.EnsureUsable in production).
	MockGuard func(ctx context.Context, q db.Querier, mockTestID, userID string) error
	WeakTTL   time.Duration
	Log       *slog.Logger
}

type Service struct {
	Deps
	repo   repository
	skills skillStore
}

func NewService(d Deps) *Service {
	if d.MockGuard == nil {
		d.MockGuard = mocktest.EnsureUsable
	}
	return &Service{Deps: d, repo: pgRepository{}, skills: skillmap.Repository{}}
}

// answersEqual compares two JSON documents structurally. The original compared
// JSON.stringify output, so {"a":1,"b":2} and {"b":2,"a":1} were "different".
func answersEqual(submitted, correct json.RawMessage) bool {
	var a, b any
	if json.Unmarshal(submitted, &a) != nil || json.Unmarshal(correct, &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// heuristicErrorType is an immediate, non-blocking hint on the attempt row; the
// AI batch remains the authoritative skill-map signal.
func heuristicErrorType(timeTaken *int, hints int) string {
	if hints > 0 {
		return "conceptual"
	}
	if timeTaken != nil && *timeTaken < 5 {
		return "careless"
	}
	return "unknown"
}

type SubmitInput struct {
	UserID, QuestionID, MockTestID string
	Answer                         json.RawMessage
	TimeTaken                      *int
	HintsUsed                      int
}

func (s *Service) Submit(ctx context.Context, in SubmitInput) (*AttemptResult, error) {
	key, err := s.repo.AnswerKey(ctx, s.DB, in.QuestionID)
	if err != nil {
		return nil, err
	}
	if key == nil {
		return nil, apperr.NotFound("Aptitude question not found")
	}
	if in.MockTestID != "" {
		if err := s.MockGuard(ctx, s.DB, in.MockTestID, in.UserID); err != nil {
			return nil, err
		}
	}

	correct := answersEqual(in.Answer, key)
	a := newAttempt{UserID: in.UserID, QuestionID: in.QuestionID, MockTestID: in.MockTestID, AttemptType: "aptitude",
		Answer: in.Answer, TimeTaken: in.TimeTaken, IsCorrect: correct, HintsUsed: in.HintsUsed}
	if in.MockTestID != "" {
		a.AttemptType = "mock_test"
	}
	if !correct {
		a.ErrorType = heuristicErrorType(in.TimeTaken, in.HintsUsed)
	}

	var ins *insertedAttempt
	if err := s.DB.WithTx(ctx, func(tx db.Querier) error {
		var err error
		if ins, err = s.repo.InsertAttempt(ctx, tx, a); err != nil {
			return err
		}
		return s.Streak.Record(ctx, tx, in.UserID)
	}); err != nil {
		return nil, err
	}

	// Side effects never block or fail the response.
	uid := in.UserID
	s.BG.Go(ctx, "aptitude-badges", func(ctx context.Context) error {
		if err := s.Badges.CheckAptitude(ctx, uid); err != nil {
			return err
		}
		return s.Badges.CheckStreak(ctx, uid)
	})
	s.BG.Go(ctx, "weak-topic-analysis", func(ctx context.Context) error { return s.analyzeWeakTopicsIfDue(ctx, uid) })
	s.BG.Go(ctx, "readiness-recompute", func(ctx context.Context) error {
		return s.Readiness.RecomputeAll(ctx, uid, readiness.AssessmentBatch)
	})
	return &AttemptResult{ins.ID, correct, ins.TopicID, ins.Difficulty}, nil
}

// analyzeWeakTopicsIfDue implements "every 5 attempts, cached 24h".
func (s *Service) analyzeWeakTopicsIfDue(ctx context.Context, userID string) error {
	total, err := s.repo.CountAttempts(ctx, s.DB, userID)
	if err != nil || total == 0 || total%weakTopicBatch != 0 {
		return err
	}
	key := cache.Key(cache.WeakTopic, userID)
	var existing json.RawMessage
	if found, err := s.Cache.Get(ctx, key, &existing); err != nil || found {
		return err // still fresh from a previous batch
	}
	perf, err := s.repo.TopicPerformance(ctx, s.DB, userID)
	if err != nil {
		return err
	}
	var input []aiclient.TopicPerformance
	byName := map[string]string{}
	for _, p := range perf {
		byName[p.TopicName] = p.TopicID
		if p.Attempts >= 5 {
			acc := 0.0
			if p.Accuracy != nil {
				acc = *p.Accuracy
			}
			input = append(input, aiclient.TopicPerformance{Topic: p.TopicName, Accuracy: acc, Attempts: int(p.Attempts)})
		}
	}
	if len(input) == 0 {
		return nil
	}
	res, err := s.AI.AnalyzeWeakTopics(ctx, input)
	if err != nil {
		return err
	}
	if err := s.Cache.Set(ctx, key, cache.WeakTopic, res, s.WeakTTL, userID); err != nil {
		return err
	}
	return s.DB.WithTx(ctx, func(tx db.Querier) error {
		for status, names := range map[skillmap.Status][]string{skillmap.Strong: res.Strong, skillmap.Weak: res.Weak, skillmap.Improving: res.Improving} {
			for _, n := range names {
				if id, ok := byName[n]; ok {
					if err := s.skills.Upsert(ctx, tx, userID, id, status); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

type NextInput struct{ UserID, Category, CompanyTierID string }

// Next picks the next question: weak topics (easy/medium) → strong topics
// (hard/medium) → anything unattempted; company-relevant first at each step.
func (s *Service) Next(ctx context.Context, in NextInput) (any, error) {
	weak, err := s.skills.TopicIDs(ctx, s.DB, in.UserID, skillmap.Weak, in.Category)
	if err != nil {
		return nil, err
	}
	strong, err := s.skills.TopicIDs(ctx, s.DB, in.UserID, skillmap.Strong, in.Category)
	if err != nil {
		return nil, err
	}
	try := func(topics, diffs []string) (string, error) {
		f := pickFilter{UserID: in.UserID, Category: in.Category, TopicIDs: topics, Difficulties: diffs}
		if in.CompanyTierID != "" {
			f.CompanyTierID = in.CompanyTierID
			if id, err := s.repo.PickQuestion(ctx, s.DB, f); err != nil || id != "" {
				return id, err
			}
			f.CompanyTierID = ""
		}
		return s.repo.PickQuestion(ctx, s.DB, f)
	}
	var picked string
	if len(weak) > 0 {
		if picked, err = try(weak, []string{"easy", "medium"}); err != nil {
			return nil, err
		}
	}
	if picked == "" && len(strong) > 0 {
		if picked, err = try(strong, []string{"hard", "medium"}); err != nil {
			return nil, err
		}
	}
	if picked == "" {
		if picked, err = try(nil, nil); err != nil {
			return nil, err
		}
	}
	if picked == "" {
		return nil, apperr.NotFound("No more questions available for this category right now")
	}
	return s.Questions.Get(ctx, picked, false, false)
}

func label(attempts int64, acc *float64) string {
	a := 0.0
	if acc != nil {
		a = *acc
	}
	switch {
	case attempts < 5:
		return "insufficient_data"
	case a >= 0.75:
		return "strong"
	case a < 0.5:
		return "weak"
	}
	return "improving"
}

func (s *Service) TopicAnalytics(ctx context.Context, userID string) ([]TopicStat, error) {
	rows, err := s.repo.TopicPerformance(ctx, s.DB, userID)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].Label = label(rows[i].Attempts, rows[i].Accuracy)
	}
	return rows, nil
}

// ---------- http ----------

type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

type submitRequest struct {
	QuestionID string          `json:"question_id"`
	Answer     json.RawMessage `json:"answer"`
	TimeTaken  *int            `json:"time_taken_seconds"`
	HintsUsed  *int            `json:"hints_used"`
	MockTestID *string         `json:"mock_test_id"`
}

func (r *submitRequest) Validate() error {
	v := validate.New()
	v.UUID("question_id", r.QuestionID)
	var obj map[string]any
	if len(r.Answer) == 0 || json.Unmarshal(r.Answer, &obj) != nil || obj == nil {
		v.Add("answer", "Invalid input: expected record")
	}
	if r.TimeTaken != nil && *r.TimeTaken <= 0 {
		v.Add("time_taken_seconds", "Too small: expected number to be >0")
	}
	if r.HintsUsed != nil && *r.HintsUsed < 0 {
		v.Add("hints_used", "Too small: expected number to be >=0")
	}
	v.OptUUID("mock_test_id", r.MockTestID)
	return v.Err()
}

func (h *Handler) Submit(w http.ResponseWriter, r *http.Request) error {
	var req submitRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	in := SubmitInput{UserID: auth.MustPrincipal(r.Context()).ID, QuestionID: req.QuestionID, Answer: req.Answer, TimeTaken: req.TimeTaken}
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

func (h *Handler) Next(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	v := validate.New()
	cat := v.QueryEnum(q, "category", "aptitude", "coding")
	if cat == "" {
		cat = "aptitude"
	}
	tier := v.QueryUUID(q, "company_tier_id")
	if err := v.Err(); err != nil {
		return err
	}
	out, err := h.svc.Next(r.Context(), NextInput{UserID: auth.MustPrincipal(r.Context()).ID, Category: cat, CompanyTierID: tier})
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"question": out})
	return nil
}

func (h *Handler) Analytics(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.svc.TopicAnalytics(r.Context(), r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"topics": rows})
	return nil
}

var _ questionReader = (*question.Service)(nil)
