package auth

import (
	"context"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// repository is the persistence contract the Service needs.
type repository interface {
	UserCredentialByEmail(ctx context.Context, q db.Querier, email string) (*credential, error)
	EmailExists(ctx context.Context, q db.Querier, email string) (bool, error)
	CreateUser(ctx context.Context, q db.Querier, in newUser) (*User, error)
	CreateCredential(ctx context.Context, q db.Querier, userID, hash string) error
	CreateSession(ctx context.Context, q db.Querier, userID, token string, expiresAt time.Time, ip, ua string) error
	SessionByToken(ctx context.Context, q db.Querier, token string) (*sessionWithUser, error)
	ExtendSession(ctx context.Context, q db.Querier, id string, expiresAt time.Time) error
	DeleteSessionByToken(ctx context.Context, q db.Querier, token string) error
	DeleteSessionByID(ctx context.Context, q db.Querier, id string) error
	AttachOnboarding(ctx context.Context, q db.Querier, userID string, tierIDs []string) error
}

type credential struct {
	User
	PasswordHash *string `db:"password"`
}

type newUser struct {
	Email          string
	FullName       string
	College        *string
	GraduationYear *int
}

// PgRepository is the Postgres implementation.
type PgRepository struct{}

func (PgRepository) UserCredentialByEmail(ctx context.Context, q db.Querier, email string) (*credential, error) {
	return db.One[credential](ctx, q,
		`SELECT u.id, u.email::text AS email, u.full_name, u.role::text AS role, u.college, u.graduation_year, u.is_active, a.password
		 FROM users u
		 LEFT JOIN account a ON a.user_id = u.id AND a.provider_id = 'credential'
		 WHERE u.email = $1`, email)
}

func (PgRepository) EmailExists(ctx context.Context, q db.Querier, email string) (bool, error) {
	v, _, err := db.Scalar[bool](ctx, q, `SELECT EXISTS (SELECT 1 FROM users WHERE email = $1)`, email)
	return v, err
}

func (PgRepository) CreateUser(ctx context.Context, q db.Querier, in newUser) (*User, error) {
	return db.One[User](ctx, q,
		`INSERT INTO users (email, full_name, college, graduation_year) VALUES ($1,$2,$3,$4)
		 RETURNING id, email::text AS email, full_name, role::text AS role, college, graduation_year, is_active`,
		in.Email, in.FullName, in.College, in.GraduationYear)
}

func (PgRepository) CreateCredential(ctx context.Context, q db.Querier, userID, hash string) error {
	_, err := q.Exec(ctx,
		`INSERT INTO account (user_id, account_id, provider_id, password) VALUES ($1::uuid, $1::uuid::text, 'credential', $2)`,
		userID, hash)
	return err
}

func (PgRepository) CreateSession(ctx context.Context, q db.Querier, userID, token string, expiresAt time.Time, ip, ua string) error {
	_, err := q.Exec(ctx,
		`INSERT INTO session (user_id, token, expires_at, ip_address, user_agent) VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,''))`,
		userID, token, expiresAt, ip, ua)
	return err
}

func (PgRepository) SessionByToken(ctx context.Context, q db.Querier, token string) (*sessionWithUser, error) {
	return db.One[sessionWithUser](ctx, q,
		`SELECT s.id AS session_id, s.token AS session_token, s.expires_at AS session_expires_at, s.updated_at AS session_updated_at,
		        u.id, u.email::text AS email, u.full_name, u.role::text AS role, u.college, u.graduation_year, u.is_active
		 FROM session s JOIN users u ON u.id = s.user_id
		 WHERE s.token = $1`, token)
}

func (PgRepository) ExtendSession(ctx context.Context, q db.Querier, id string, expiresAt time.Time) error {
	_, err := q.Exec(ctx, `UPDATE session SET expires_at = $2 WHERE id = $1`, id, expiresAt)
	return err
}

func (PgRepository) DeleteSessionByToken(ctx context.Context, q db.Querier, token string) error {
	_, err := q.Exec(ctx, `DELETE FROM session WHERE token = $1`, token)
	return err
}

func (PgRepository) DeleteSessionByID(ctx context.Context, q db.Querier, id string) error {
	_, err := q.Exec(ctx, `DELETE FROM session WHERE id = $1`, id)
	return err
}

// AttachOnboarding creates the rows the onboarding flow needs beyond the user:
// a streak row, the chosen target companies, and a zeroed readiness row per
// target so /readiness/:userId returns something sane immediately.
func (PgRepository) AttachOnboarding(ctx context.Context, q db.Querier, userID string, tierIDs []string) error {
	if _, err := q.Exec(ctx,
		`INSERT INTO student_streaks (user_id, current_streak, longest_streak) VALUES ($1,0,0) ON CONFLICT (user_id) DO NOTHING`,
		userID); err != nil {
		return err
	}
	for i, tier := range tierIDs {
		if _, err := q.Exec(ctx,
			`INSERT INTO user_target_companies (user_id, company_tier_id, priority) VALUES ($1,$2,$3)
			 ON CONFLICT (user_id, company_tier_id) DO NOTHING`, userID, tier, i+1); err != nil {
			return err
		}
		if _, err := q.Exec(ctx,
			`INSERT INTO readiness_scores (user_id, company_tier_id, score, probability) VALUES ($1,$2,0,0)
			 ON CONFLICT (user_id, company_tier_id) DO NOTHING`, userID, tier); err != nil {
			return err
		}
	}
	return nil
}
