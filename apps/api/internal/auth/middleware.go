package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
)

type ctxKey struct{}

// FromContext returns the authenticated principal set by RequireAuth.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// MustPrincipal is for handlers mounted behind RequireAuth.
func MustPrincipal(ctx context.Context) Principal {
	p, _ := FromContext(ctx)
	return p
}

// WithPrincipal attaches p (used by tests).
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

const (
	sessionCookie       = "abhyx.session_token"
	legacySessionCookie = "better-auth.session_token" // accepted so sessions issued before the rename keep working
)

// PresentedToken extracts the credential from `Authorization: Bearer` or the session cookie.
func PresentedToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	for _, name := range []string{sessionCookie, legacySessionCookie} {
		if c, err := r.Cookie(name); err == nil {
			return c.Value
		}
	}
	return ""
}

// Authenticator is satisfied by *Service.
type Authenticator interface {
	Authenticate(ctx context.Context, presented string) (*ActiveSession, error)
}

// RequireAuth rejects requests without a valid, active session.
func RequireAuth(a Authenticator) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			presented := PresentedToken(r)
			if presented == "" {
				httpx.WriteError(w, r, apperr.Unauthorized("Missing or invalid session"))
				return
			}
			sess, err := a.Authenticate(r.Context(), presented)
			if err != nil {
				httpx.WriteError(w, r, apperr.Unauthorized("Invalid or expired session").WithCause(err))
				return
			}
			if sess == nil {
				httpx.WriteError(w, r, apperr.Unauthorized("Missing or invalid session"))
				return
			}
			if !sess.User.IsActive {
				httpx.WriteError(w, r, apperr.Unauthorized("Account is no longer active"))
				return
			}
			p := Principal{ID: sess.User.ID, Role: sess.User.Role, Email: sess.User.Email, FullName: sess.User.FullName, SessionID: sess.SessionID}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
		})
	}
}

// RequireRole restricts a route to the given roles. Must run after RequireAuth.
func RequireRole(roles ...Role) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := FromContext(r.Context())
			if !ok {
				httpx.WriteError(w, r, apperr.Unauthorized())
				return
			}
			for _, role := range roles {
				if p.Role == role {
					next.ServeHTTP(w, r)
					return
				}
			}
			httpx.WriteError(w, r, apperr.Forbidden("Insufficient role"))
		})
	}
}

// SelfOrAdmin lets a student act only on their own resources.
func SelfOrAdmin(param string) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := FromContext(r.Context())
			if !ok {
				httpx.WriteError(w, r, apperr.Unauthorized())
				return
			}
			if p.Role == RoleAdmin || p.ID == r.PathValue(param) {
				next.ServeHTTP(w, r)
				return
			}
			httpx.WriteError(w, r, apperr.Forbidden("Cannot access another user's resource"))
		})
	}
}

// EnsureOwnerOrAdmin is the in-service equivalent for resources addressed by
// their own id (submissions, mock tests, interview sessions) rather than a
// userId path param. A missing owner row should be reported as NotFound by the caller first.
func EnsureOwnerOrAdmin(p Principal, ownerID string) error {
	if p.Role == RoleAdmin || p.ID == ownerID {
		return nil
	}
	return apperr.Forbidden("Cannot access another user's resource")
}
