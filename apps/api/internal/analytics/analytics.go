// Package analytics aggregates the student dashboard into one round trip.
package analytics

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/assessment"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/readiness"
	"github.com/abhyx/abhyx/apps/api/internal/user"
)

type CodingProgress struct {
	Week       time.Time `db:"week" json:"week"`
	Difficulty string    `db:"difficulty" json:"difficulty"`
	Solved     int64     `db:"solved" json:"solved"`
}

type InterviewRadar struct {
	RoundType              string    `db:"round_type" json:"round_type"`
	TechnicalAccuracy      *float64  `db:"technical_accuracy" json:"technical_accuracy"`
	CommunicationClarity   *float64  `db:"communication_clarity" json:"communication_clarity"`
	ProblemSolvingApproach *float64  `db:"problem_solving_approach" json:"problem_solving_approach"`
	DepthOfKnowledge       *float64  `db:"depth_of_knowledge" json:"depth_of_knowledge"`
	HRReadiness            *float64  `db:"hr_readiness" json:"hr_readiness"`
	OverallScore           *float64  `db:"overall_score" json:"overall_score"`
	CreatedAt              time.Time `db:"created_at" json:"created_at"`
}

type Repository struct{}

// CodingProgress buckets accepted solves per week and difficulty.
func (Repository) CodingProgress(ctx context.Context, q db.Querier, userID string) ([]CodingProgress, error) {
	return db.Select[CodingProgress](ctx, q, `
		SELECT date_trunc('week', cs.submitted_at) AS week, q.difficulty::text AS difficulty,
		       COUNT(*) FILTER (WHERE cs.status = 'accepted') AS solved
		FROM code_submissions cs JOIN questions q ON q.id = cs.question_id
		WHERE cs.user_id = $1 GROUP BY week, q.difficulty ORDER BY week, q.difficulty`, userID)
}

func (Repository) InterviewRadar(ctx context.Context, q db.Querier, userID string) ([]InterviewRadar, error) {
	return db.Select[InterviewRadar](ctx, q, `
		SELECT DISTINCT ON (s.round_type)
		       s.round_type::text AS round_type, sc.technical_accuracy::float8 AS technical_accuracy,
		       sc.communication_clarity::float8 AS communication_clarity, sc.problem_solving_approach::float8 AS problem_solving_approach,
		       sc.depth_of_knowledge::float8 AS depth_of_knowledge, sc.hr_readiness::float8 AS hr_readiness,
		       sc.overall_score::float8 AS overall_score, sc.created_at
		FROM interview_scorecards sc JOIN interview_sessions s ON s.id = sc.session_id
		WHERE s.user_id = $1 ORDER BY s.round_type, sc.created_at DESC`, userID)
}

type readinessReader interface {
	Profile(ctx context.Context, userID string) ([]readiness.Profile, error)
}
type topicReader interface {
	TopicAnalytics(ctx context.Context, userID string) ([]assessment.TopicStat, error)
}
type activityReader interface {
	Streak(ctx context.Context, id string) (user.Streak, error)
	ActivityDates(ctx context.Context, id string) ([]string, error)
}

// Dashboard is the single-call payload for the student dashboard.
type Dashboard struct {
	Readiness      []readiness.Profile    `json:"readiness"`
	TopicHeatmap   []assessment.TopicStat `json:"topic_heatmap"`
	CodingProgress []CodingProgress       `json:"coding_progress"`
	InterviewRadar []InterviewRadar       `json:"interview_radar"`
	Streak         user.Streak            `json:"streak"`
	ActivityDates  []string               `json:"activity_dates"`
}

type Service struct {
	db        db.Querier
	repo      Repository
	readiness readinessReader
	topics    topicReader
	activity  activityReader
}

func NewService(q db.Querier, r readinessReader, t topicReader, a activityReader) *Service {
	return &Service{db: q, readiness: r, topics: t, activity: a}
}

// Dashboard runs the six independent reads concurrently and fails on the first error.
func (s *Service) Dashboard(ctx context.Context, userID string) (*Dashboard, error) {
	var (
		out   Dashboard
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				mu.Lock()
				if first == nil {
					first = err
					cancel()
				}
				mu.Unlock()
			}
		}()
	}
	run(func() (err error) { out.Readiness, err = s.readiness.Profile(ctx, userID); return })
	run(func() (err error) { out.TopicHeatmap, err = s.topics.TopicAnalytics(ctx, userID); return })
	run(func() (err error) { out.CodingProgress, err = s.repo.CodingProgress(ctx, s.db, userID); return })
	run(func() (err error) { out.InterviewRadar, err = s.repo.InterviewRadar(ctx, s.db, userID); return })
	run(func() (err error) { out.Streak, err = s.activity.Streak(ctx, userID); return })
	run(func() (err error) { out.ActivityDates, err = s.activity.ActivityDates(ctx, userID); return })
	wg.Wait()
	if first != nil {
		return nil, first
	}
	return &out, nil
}

type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

func (h *Handler) Dashboard(w http.ResponseWriter, r *http.Request) error {
	d, err := h.svc.Dashboard(r.Context(), r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, d)
	return nil
}
