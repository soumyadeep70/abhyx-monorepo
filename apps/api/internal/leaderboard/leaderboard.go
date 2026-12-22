// Package leaderboard serves rankings from the mv_leaderboard materialized view.
package leaderboard

import (
	"context"
	"net/http"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
)

type base struct {
	UserID        string  `db:"user_id" json:"user_id"`
	FullName      string  `db:"full_name" json:"full_name"`
	College       *string `db:"college" json:"college"`
	AvgReadiness  float64 `db:"avg_readiness_score" json:"avg_readiness_score"`
	BestReadiness float64 `db:"best_readiness_score" json:"best_readiness_score"`
	CurrentStreak int32   `db:"current_streak" json:"current_streak"`
	LongestStreak int32   `db:"longest_streak" json:"longest_streak"`
}

type OverallRow struct {
	base
	OverallRank int64 `db:"overall_rank" json:"overall_rank"`
}

type CollegeRow struct {
	base
	CollegeRank int64 `db:"college_rank" json:"college_rank"`
}

type StreakRow struct {
	UserID        string  `db:"user_id" json:"user_id"`
	FullName      string  `db:"full_name" json:"full_name"`
	College       *string `db:"college" json:"college"`
	CurrentStreak int32   `db:"current_streak" json:"current_streak"`
	LongestStreak int32   `db:"longest_streak" json:"longest_streak"`
}

const cols = `user_id, full_name, college, avg_readiness_score::float8 AS avg_readiness_score, best_readiness_score::float8 AS best_readiness_score, current_streak, longest_streak`

type Service struct{ db db.Querier }

func NewService(q db.Querier) *Service { return &Service{q} }

// Refresh rebuilds the view. CONCURRENTLY needs the unique index from migration 007
// and avoids blocking readers.
func (s *Service) Refresh(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `REFRESH MATERIALIZED VIEW CONCURRENTLY mv_leaderboard`)
	return err
}

func (s *Service) Get(ctx context.Context, scope, college string, limit int) (any, error) {
	switch scope {
	case "streak":
		return db.Select[StreakRow](ctx, s.db,
			`SELECT user_id, full_name, college, current_streak, longest_streak FROM mv_leaderboard
			 ORDER BY current_streak DESC, longest_streak DESC, user_id LIMIT $1`, limit)
	case "college":
		if college == "" {
			return []CollegeRow{}, nil
		}
		return db.Select[CollegeRow](ctx, s.db,
			`SELECT `+cols+`, college_rank FROM mv_leaderboard WHERE college = $1 ORDER BY college_rank, user_id LIMIT $2`, college, limit)
	}
	return db.Select[OverallRow](ctx, s.db,
		`SELECT `+cols+`, overall_rank FROM mv_leaderboard ORDER BY overall_rank, user_id LIMIT $1`, limit)
}

type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	v := validate.New()
	scope := v.QueryEnum(q, "scope", "overall", "college", "streak")
	if scope == "" {
		scope = "overall"
	}
	limit := v.QueryInt(q, "limit", 50, 1, 100)
	if err := v.Err(); err != nil {
		return err
	}
	rows, err := h.svc.Get(r.Context(), scope, q.Get("college"), limit)
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"leaderboard": rows})
	return nil
}

func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) error {
	if err := h.svc.Refresh(r.Context()); err != nil {
		return err
	}
	httpx.NoContent(w)
	return nil
}
