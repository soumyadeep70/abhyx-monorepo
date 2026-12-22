package auth

import (
	"context"
	"errors"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// EnsureAdmin is the deliberate side door for creating admins (public
// registration can only ever create students). It creates the account if the
// email is new, otherwise just promotes the existing user; re-running is safe.
// An existing user's password is never changed.
func (s *Service) EnsureAdmin(ctx context.Context, email, password, fullName string) (userID string, created bool, err error) {
	email = normalizeEmail(email)
	if len(password) < 8 {
		return "", false, errors.New("password must be at least 8 characters")
	}
	err = s.db.WithTx(ctx, func(tx db.Querier) error {
		existing, err := s.repo.UserCredentialByEmail(ctx, tx, email)
		if err != nil {
			return err
		}
		if existing != nil {
			userID = existing.ID
		} else {
			hash, err := HashPassword(password, s.opts.BcryptCost)
			if err != nil {
				return err
			}
			u, err := s.repo.CreateUser(ctx, tx, newUser{Email: email, FullName: fullName})
			if err != nil {
				return err
			}
			if err := s.repo.CreateCredential(ctx, tx, u.ID, hash); err != nil {
				return err
			}
			if err := s.repo.AttachOnboarding(ctx, tx, u.ID, nil); err != nil {
				return err
			}
			userID, created = u.ID, true
		}
		_, err = tx.Exec(ctx, `UPDATE users SET role = 'admin' WHERE id = $1`, userID)
		return err
	})
	return userID, created, err
}
