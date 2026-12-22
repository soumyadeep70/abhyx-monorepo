// Package company serves the company/tier catalogue and exposes tier
// weights to the scoring features.
package company

import (
	"context"
	"net/http"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
)

// TierWeights is a company tier with its readiness weights (sum = 100).
type TierWeights struct {
	ID                string `db:"id" json:"id"`
	CompanyID         string `db:"company_id" json:"company_id"`
	CompanyName       string `db:"company_name" json:"company_name"`
	TierName          string `db:"tier_name" json:"tier_name"`
	AptitudeWeight    int    `db:"aptitude_weight" json:"aptitude_weight"`
	CodingWeight      int    `db:"coding_weight" json:"coding_weight"`
	ResumeWeight      int    `db:"resume_weight" json:"resume_weight"`
	InterviewWeight   int    `db:"interview_weight" json:"interview_weight"`
	ConsistencyWeight int    `db:"consistency_weight" json:"consistency_weight"`
}

// ListItem is one (company, tier) row of the catalogue.
type ListItem struct {
	CompanyID         string  `db:"company_id" json:"company_id"`
	CompanyName       string  `db:"company_name" json:"company_name"`
	LogoURL           *string `db:"logo_url" json:"logo_url"`
	TierID            string  `db:"tier_id" json:"tier_id"`
	TierName          string  `db:"tier_name" json:"tier_name"`
	AptitudeWeight    int     `db:"aptitude_weight" json:"aptitude_weight"`
	CodingWeight      int     `db:"coding_weight" json:"coding_weight"`
	ResumeWeight      int     `db:"resume_weight" json:"resume_weight"`
	InterviewWeight   int     `db:"interview_weight" json:"interview_weight"`
	ConsistencyWeight int     `db:"consistency_weight" json:"consistency_weight"`
}

// TierDetail is one tier row plus its company name.
type TierDetail struct {
	ID                string    `db:"id" json:"id"`
	CompanyID         string    `db:"company_id" json:"company_id"`
	TierName          string    `db:"tier_name" json:"tier_name"`
	AptitudeWeight    int       `db:"aptitude_weight" json:"aptitude_weight"`
	CodingWeight      int       `db:"coding_weight" json:"coding_weight"`
	ResumeWeight      int       `db:"resume_weight" json:"resume_weight"`
	InterviewWeight   int       `db:"interview_weight" json:"interview_weight"`
	ConsistencyWeight int       `db:"consistency_weight" json:"consistency_weight"`
	IsActive          bool      `db:"is_active" json:"is_active"`
	CreatedAt         time.Time `db:"created_at" json:"created_at"`
	CompanyName       string    `db:"company_name" json:"company_name"`
}

// Repository reads the catalogue.
type Repository struct{}

func (Repository) List(ctx context.Context, q db.Querier) ([]ListItem, error) {
	return db.Select[ListItem](ctx, q, `
		SELECT c.id AS company_id, c.name AS company_name, c.logo_url,
		       ct.id AS tier_id, ct.tier_name,
		       ct.aptitude_weight::int AS aptitude_weight, ct.coding_weight::int AS coding_weight,
		       ct.resume_weight::int AS resume_weight, ct.interview_weight::int AS interview_weight,
		       ct.consistency_weight::int AS consistency_weight
		FROM companies c
		JOIN company_tiers ct ON ct.company_id = c.id AND ct.is_active
		WHERE c.is_active
		ORDER BY c.name, ct.tier_name`)
}

func (Repository) Tier(ctx context.Context, q db.Querier, id string) (*TierDetail, error) {
	return db.One[TierDetail](ctx, q, `
		SELECT ct.id, ct.company_id, ct.tier_name,
		       ct.aptitude_weight::int AS aptitude_weight, ct.coding_weight::int AS coding_weight,
		       ct.resume_weight::int AS resume_weight, ct.interview_weight::int AS interview_weight,
		       ct.consistency_weight::int AS consistency_weight,
		       ct.is_active, ct.created_at,
		       c.name AS company_name
		FROM company_tiers ct JOIN companies c ON c.id = ct.company_id
		WHERE ct.id = $1`, id)
}

// Weights returns a tier's weights, or (nil, nil) when it does not exist.
func (Repository) Weights(ctx context.Context, q db.Querier, id string) (*TierWeights, error) {
	return db.One[TierWeights](ctx, q, weightsSQL+` WHERE ct.id = $1`, id)
}

// TargetsFor returns the tiers a user has chosen as targets.
func (Repository) TargetsFor(ctx context.Context, q db.Querier, userID string) ([]TierWeights, error) {
	return db.Select[TierWeights](ctx, q, weightsSQL+`
		JOIN user_target_companies utc ON utc.company_tier_id = ct.id WHERE utc.user_id = $1`, userID)
}

const weightsSQL = `
	SELECT ct.id, ct.company_id, c.name AS company_name, ct.tier_name,
	       ct.aptitude_weight::int AS aptitude_weight, ct.coding_weight::int AS coding_weight,
	       ct.resume_weight::int AS resume_weight, ct.interview_weight::int AS interview_weight,
	       ct.consistency_weight::int AS consistency_weight
	FROM company_tiers ct JOIN companies c ON c.id = ct.company_id`

// Handler serves /companies.
type Handler struct {
	db   db.Querier
	repo Repository
}

func NewHandler(q db.Querier) *Handler { return &Handler{db: q} }

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.repo.List(r.Context(), h.db)
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"companies": rows})
	return nil
}

func (h *Handler) Tier(w http.ResponseWriter, r *http.Request) error {
	t, err := h.repo.Tier(r.Context(), h.db, r.PathValue("tierId"))
	if err != nil {
		return err
	}
	if t == nil {
		return apperr.NotFound("Company tier not found")
	}
	httpx.OK(w, map[string]any{"tier": t})
	return nil
}
