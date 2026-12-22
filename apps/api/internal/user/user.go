// Package user serves profile, target-company and activity endpoints.
package user

import (
	"context"
	"net/http"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
)

type Profile struct {
	ID             string    `db:"id" json:"id"`
	Email          string    `db:"email" json:"email"`
	FullName       string    `db:"full_name" json:"full_name"`
	Role           string    `db:"role" json:"role"`
	College        *string   `db:"college" json:"college"`
	GraduationYear *int32    `db:"graduation_year" json:"graduation_year"`
	CreatedAt      time.Time `db:"created_at" json:"created_at"`
}

type TargetCompany struct {
	CompanyTierID string    `db:"company_tier_id" json:"company_tier_id"`
	Priority      *int16    `db:"priority" json:"priority"`
	AddedAt       time.Time `db:"added_at" json:"added_at"`
	TierName      string    `db:"tier_name" json:"tier_name"`
	CompanyName   string    `db:"company_name" json:"company_name"`
}

type Streak struct {
	CurrentStreak  int32   `db:"current_streak" json:"current_streak"`
	LongestStreak  int32   `db:"longest_streak" json:"longest_streak"`
	LastActiveDate *string `db:"last_active_date" json:"last_active_date"`
}

// Repository holds the SQL. Exported so analytics can reuse Streak/Activity.
type Repository struct{}

func (Repository) Profile(ctx context.Context, q db.Querier, id string) (*Profile, error) {
	return db.One[Profile](ctx, q,
		`SELECT id, email::text AS email, full_name, role::text AS role, college, graduation_year, created_at FROM users WHERE id = $1`, id)
}

func (Repository) TargetCompanies(ctx context.Context, q db.Querier, id string) ([]TargetCompany, error) {
	return db.Select[TargetCompany](ctx, q, `
		SELECT utc.company_tier_id, utc.priority, utc.added_at, ct.tier_name, c.name AS company_name
		FROM user_target_companies utc
		JOIN company_tiers ct ON ct.id = utc.company_tier_id
		JOIN companies c ON c.id = ct.company_id
		WHERE utc.user_id = $1
		ORDER BY utc.priority NULLS LAST, utc.added_at`, id)
}

// ReplaceTargets swaps the user's whole target set. Tiers dropped from the set
// also lose their readiness_scores row: the leaderboard averages every row in
// that table, so stale rows for abandoned targets would otherwise distort rank.
func (Repository) ReplaceTargets(ctx context.Context, q db.Querier, id string, tierIDs []string) error {
	if _, err := q.Exec(ctx, `DELETE FROM user_target_companies WHERE user_id = $1`, id); err != nil {
		return err
	}
	if _, err := q.Exec(ctx,
		`DELETE FROM readiness_scores WHERE user_id = $1 AND company_tier_id <> ALL($2::uuid[])`, id, tierIDs); err != nil {
		return err
	}
	for i, tier := range tierIDs {
		if _, err := q.Exec(ctx,
			`INSERT INTO user_target_companies (user_id, company_tier_id, priority) VALUES ($1,$2,$3)`, id, tier, i+1); err != nil {
			return err
		}
		if _, err := q.Exec(ctx,
			`INSERT INTO readiness_scores (user_id, company_tier_id, score, probability) VALUES ($1,$2,0,0)
			 ON CONFLICT (user_id, company_tier_id) DO NOTHING`, id, tier); err != nil {
			return err
		}
	}
	return nil
}

func (Repository) Streak(ctx context.Context, q db.Querier, id string) (Streak, error) {
	s, err := db.One[Streak](ctx, q,
		`SELECT current_streak, longest_streak, last_active_date::text AS last_active_date FROM student_streaks WHERE user_id = $1`, id)
	if err != nil || s == nil {
		return Streak{}, err
	}
	return *s, nil
}

// ActivityDates returns YYYY-MM-DD strings for the heatmap.
func (Repository) ActivityDates(ctx context.Context, q db.Querier, id string, sinceDays int) ([]string, error) {
	return db.Strings(ctx, q,
		`SELECT activity_date::text FROM student_activity_log
		 WHERE user_id = $1 AND activity_date >= (CURRENT_DATE - $2::int) ORDER BY activity_date`, id, sinceDays)
}

// Service is the use-case layer.
type Service struct {
	db   db.DB
	repo Repository
}

func NewService(d db.DB) *Service { return &Service{db: d} }

type ProfileView struct {
	Profile         Profile         `json:"profile"`
	TargetCompanies []TargetCompany `json:"target_companies"`
	Streak          Streak          `json:"streak"`
}

func (s *Service) GetProfile(ctx context.Context, id string) (*ProfileView, error) {
	p, err := s.repo.Profile(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, apperr.NotFound("User not found")
	}
	tc, err := s.repo.TargetCompanies(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	st, err := s.repo.Streak(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	return &ProfileView{*p, tc, st}, nil
}

func (s *Service) ReplaceTargets(ctx context.Context, id string, tierIDs []string) ([]TargetCompany, error) {
	seen := map[string]bool{}
	uniq := make([]string, 0, len(tierIDs))
	for _, t := range tierIDs {
		if !seen[t] {
			seen[t] = true
			uniq = append(uniq, t)
		}
	}
	if err := s.db.WithTx(ctx, func(tx db.Querier) error { return s.repo.ReplaceTargets(ctx, tx, id, uniq) }); err != nil {
		return nil, err
	}
	return s.repo.TargetCompanies(ctx, s.db, id)
}

// Handler serves /users/{userId}/...
type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

func (h *Handler) GetProfile(w http.ResponseWriter, r *http.Request) error {
	v, err := h.svc.GetProfile(r.Context(), r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, v)
	return nil
}

func (h *Handler) GetTargets(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.svc.repo.TargetCompanies(r.Context(), h.svc.db, r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"target_companies": rows})
	return nil
}

type updateTargetsRequest struct {
	TierIDs []string `json:"target_company_tier_ids"`
}

func (u *updateTargetsRequest) Validate() error {
	c := validate.New()
	if len(u.TierIDs) < 1 {
		c.Add("target_company_tier_ids", "Too small: expected array to have >=1 items")
	}
	if len(u.TierIDs) > 10 {
		c.Add("target_company_tier_ids", "Too big: expected array to have <=10 items")
	}
	c.UUIDs("target_company_tier_ids", u.TierIDs)
	return c.Err()
}

func (h *Handler) PutTargets(w http.ResponseWriter, r *http.Request) error {
	var req updateTargetsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	rows, err := h.svc.ReplaceTargets(r.Context(), r.PathValue("userId"), req.TierIDs)
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"target_companies": rows})
	return nil
}

func (h *Handler) GetActivity(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("userId")
	st, err := h.svc.repo.Streak(r.Context(), h.svc.db, id)
	if err != nil {
		return err
	}
	dates, err := h.svc.repo.ActivityDates(r.Context(), h.svc.db, id, 365)
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"streak": st, "activity_dates": dates})
	return nil
}

// Reader exposes the read paths other features (analytics) reuse.
func (s *Service) Streak(ctx context.Context, id string) (Streak, error) {
	return s.repo.Streak(ctx, s.db, id)
}
func (s *Service) ActivityDates(ctx context.Context, id string) ([]string, error) {
	return s.repo.ActivityDates(ctx, s.db, id, 365)
}
