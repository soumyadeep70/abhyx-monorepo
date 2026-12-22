package auth

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// Options configure the Service.
type Options struct {
	Secret     string
	SessionTTL time.Duration // hard lifetime
	UpdateAge  time.Duration // sliding-renewal interval
	BcryptCost int
	Now        func() time.Time
}

// Service owns the account + session lifecycle.
type Service struct {
	db     db.DB
	repo   repository
	signer Signer
	opts   Options
	log    *slog.Logger
	// dummyHash lets Login spend equal CPU for unknown emails (no user-enumeration timing oracle).
	dummyHash string
}

// NewService wires the Service with the Postgres repository.
func NewService(d db.DB, log *slog.Logger, o Options) *Service {
	return newService(d, PgRepository{}, log, o)
}

func newService(d db.DB, r repository, log *slog.Logger, o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	h, _ := HashPassword("timing-equaliser", o.BcryptCost)
	return &Service{db: d, repo: r, signer: NewSigner(o.Secret), opts: o, log: log, dummyHash: h}
}

// Signer exposes token signing for the compat endpoints.
func (s *Service) Signer() Signer { return s.signer }

// RegisterInput is validated by the handler.
type RegisterInput struct {
	Email          string
	Password       string
	FullName       string
	College        *string
	GraduationYear *int
	TargetTierIDs  []string
}

// ClientInfo is recorded on the session for auditing.
type ClientInfo struct{ IP, UserAgent string }

// Result is returned by Register/Login.
type Result struct {
	User  User
	Token string
}

func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

// Register creates the user, credential, session and onboarding rows in ONE
// transaction. (The original did onboarding in a second transaction and could
// leave an account without streak/target rows if it failed in between.)
func (s *Service) Register(ctx context.Context, in RegisterInput, ci ClientInfo) (*Result, error) {
	email := normalizeEmail(in.Email)
	exists, err := s.repo.EmailExists(ctx, s.db, email)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, apperr.Conflict("User already exists. Use another email.")
	}
	hash, err := HashPassword(in.Password, s.opts.BcryptCost)
	if err != nil {
		return nil, err
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}

	var user *User
	err = s.db.WithTx(ctx, func(tx db.Querier) error {
		var err error
		user, err = s.repo.CreateUser(ctx, tx, newUser{Email: email, FullName: in.FullName, College: in.College, GraduationYear: in.GraduationYear})
		if err != nil {
			return err
		}
		if err = s.repo.CreateCredential(ctx, tx, user.ID, hash); err != nil {
			return err
		}
		if err = s.repo.CreateSession(ctx, tx, user.ID, token, s.opts.Now().Add(s.opts.SessionTTL), ci.IP, ci.UserAgent); err != nil {
			return err
		}
		return s.repo.AttachOnboarding(ctx, tx, user.ID, in.TargetTierIDs)
	})
	if err != nil {
		if pe, ok := db.PgError(err); ok && pe.Code == "23505" && strings.Contains(pe.ConstraintName, "email") {
			return nil, apperr.Conflict("User already exists. Use another email.") // lost a race with a concurrent signup
		}
		return nil, err
	}
	return &Result{User: *user, Token: token}, nil
}

// Login verifies credentials and opens a session.
func (s *Service) Login(ctx context.Context, email, password string, ci ClientInfo) (*Result, error) {
	invalid := apperr.Unauthorized("Invalid email or password")
	cred, err := s.repo.UserCredentialByEmail(ctx, s.db, normalizeEmail(email))
	if err != nil {
		return nil, err
	}
	if cred == nil || cred.PasswordHash == nil {
		VerifyPassword(password, s.dummyHash)
		return nil, invalid
	}
	if !VerifyPassword(password, *cred.PasswordHash) {
		return nil, invalid
	}
	if !cred.IsActive {
		return nil, apperr.Unauthorized("Account is no longer active")
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	if err := s.repo.CreateSession(ctx, s.db, cred.ID, token, s.opts.Now().Add(s.opts.SessionTTL), ci.IP, ci.UserAgent); err != nil {
		return nil, err
	}
	return &Result{User: cred.User, Token: token}, nil
}

// ActiveSession is a validated session plus its user.
type ActiveSession struct {
	User      User
	SessionID string
	Token     string
	ExpiresAt time.Time
}

// Authenticate resolves a bearer/cookie value to a live session. It returns
// (nil, nil) when the value is unknown, tampered with, or expired. A session
// idle for longer than UpdateAge is silently extended (sliding expiry).
func (s *Service) Authenticate(ctx context.Context, presented string) (*ActiveSession, error) {
	token, ok := s.signer.Open(presented)
	if !ok {
		return nil, nil
	}
	row, err := s.repo.SessionByToken(ctx, s.db, token)
	if err != nil || row == nil {
		return nil, err
	}
	now := s.opts.Now()
	if !row.SessionExpiresAt.After(now) {
		_ = s.repo.DeleteSessionByID(ctx, s.db, row.SessionID)
		return nil, nil
	}
	expires := row.SessionExpiresAt
	// better-auth rule: renew once updateAge has elapsed since the last renewal.
	if !row.SessionExpiresAt.Add(-s.opts.SessionTTL).Add(s.opts.UpdateAge).After(now) {
		expires = now.Add(s.opts.SessionTTL)
		if err := s.repo.ExtendSession(ctx, s.db, row.SessionID, expires); err != nil {
			s.log.Warn("session extend failed", "err", err)
			expires = row.SessionExpiresAt
		}
	}
	return &ActiveSession{User: row.User, SessionID: row.SessionID, Token: row.SessionToken, ExpiresAt: expires}, nil
}

// Logout revokes the session; an unknown/expired one is a silent no-op.
func (s *Service) Logout(ctx context.Context, presented string) error {
	token, ok := s.signer.Open(presented)
	if !ok {
		return nil
	}
	return s.repo.DeleteSessionByToken(ctx, s.db, token)
}
