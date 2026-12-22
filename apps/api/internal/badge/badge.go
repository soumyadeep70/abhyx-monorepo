// Package badge awards gamification badges. The catalogue is small and
// curated (seed 000), so each rule is a plain SQL check rather than a generic
// rule engine. Every Check* method is meant to run in the background: a
// failure must never fail the parent request.
package badge

import (
	"context"
	"net/http"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"time"
)

// Checker is what feature services call after the events that can earn a badge.
type Checker interface {
	CheckStreak(ctx context.Context, userID string) error
	CheckCoding(ctx context.Context, userID string) error
	CheckAptitude(ctx context.Context, userID string) error
	CheckInterview(ctx context.Context, userID string, overallScore float64) error
	CheckResume(ctx context.Context, userID string, atsScore float64) error
	CheckMockTest(ctx context.Context, userID string) error
}

// Service is the Postgres-backed Checker.
type Service struct{ db db.Querier }

func NewService(q db.Querier) *Service { return &Service{q} }

func (s *Service) award(ctx context.Context, userID, code string) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO user_badges (user_id, badge_id)
		 SELECT $1, id FROM badges WHERE code = $2 AND is_active
		 ON CONFLICT DO NOTHING`, userID, code)
	return err
}

func (s *Service) CheckStreak(ctx context.Context, userID string) error {
	n, _, err := db.Scalar[int32](ctx, s.db, `SELECT current_streak FROM student_streaks WHERE user_id = $1`, userID)
	if err != nil {
		return err
	}
	if n >= 10 {
		if err := s.award(ctx, userID, "ten_day_streak"); err != nil {
			return err
		}
	}
	if n >= 30 {
		return s.award(ctx, userID, "thirty_day_streak")
	}
	return nil
}

func (s *Service) CheckCoding(ctx context.Context, userID string) error {
	n, _, err := db.Scalar[int64](ctx, s.db,
		`SELECT COUNT(DISTINCT question_id) FROM code_submissions WHERE user_id = $1 AND status = 'accepted'`, userID)
	if err != nil {
		return err
	}
	if n >= 50 {
		return s.award(ctx, userID, "dsa_master")
	}
	return nil
}

func (s *Service) CheckAptitude(ctx context.Context, userID string) error {
	n, _, err := db.Scalar[int64](ctx, s.db, `
		SELECT COUNT(*) FROM (
		  SELECT date_trunc('hour', created_at) AS bucket
		  FROM assessment_attempts
		  WHERE user_id = $1 AND attempt_type = 'aptitude'
		  GROUP BY bucket HAVING AVG(is_correct::int) >= 0.9
		) t`, userID)
	if err != nil {
		return err
	}
	if n >= 5 {
		return s.award(ctx, userID, "aptitude_ace")
	}
	return nil
}

func (s *Service) CheckInterview(ctx context.Context, userID string, overall float64) error {
	if overall >= 80 {
		return s.award(ctx, userID, "interview_ready")
	}
	return nil
}

func (s *Service) CheckResume(ctx context.Context, userID string, ats float64) error {
	if ats >= 85 {
		return s.award(ctx, userID, "resume_polished")
	}
	return nil
}

func (s *Service) CheckMockTest(ctx context.Context, userID string) error {
	return s.award(ctx, userID, "first_mock_test")
}

// Badge is a catalogue entry with the user's earn date, if any.
type Badge struct {
	Code        string     `db:"code" json:"code"`
	Name        string     `db:"name" json:"name"`
	Description *string    `db:"description" json:"description"`
	IconURL     *string    `db:"icon_url" json:"icon_url"`
	EarnedAt    *time.Time `db:"earned_at" json:"earned_at"`
}

// List returns every active badge, earned ones first.
func (s *Service) List(ctx context.Context, userID string) ([]Badge, error) {
	return db.Select[Badge](ctx, s.db, `
		SELECT b.code, b.name, b.description, b.icon_url, ub.earned_at
		FROM badges b
		LEFT JOIN user_badges ub ON ub.badge_id = b.id AND ub.user_id = $1
		WHERE b.is_active
		ORDER BY (ub.earned_at IS NULL), ub.earned_at DESC`, userID)
}

// Handler serves GET /users/{userId}/badges.
type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error {
	badges, err := h.svc.List(r.Context(), r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"badges": badges})
	return nil
}
