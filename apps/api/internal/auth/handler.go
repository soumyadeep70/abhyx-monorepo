package auth

import (
	"net/http"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
)

// Handler serves /auth/* endpoints.
type Handler struct {
	svc  *Service
	hops int
}

func NewHandler(svc *Service, trustedHops int) *Handler { return &Handler{svc, trustedHops} }

type registerRequest struct {
	Email          string   `json:"email"`
	Password       string   `json:"password"`
	FullName       string   `json:"full_name"`
	College        *string  `json:"college"`
	GraduationYear *int     `json:"graduation_year"`
	TargetTierIDs  []string `json:"target_company_tier_ids"`
}

func (r *registerRequest) Validate() error {
	c := validate.New()
	if !validate.IsEmail(r.Email) {
		c.Add("email", "Invalid email address")
	}
	if len(r.Password) < 8 {
		c.Add("password", "Password must be at least 8 characters")
	}
	if len(r.Password) > 128 {
		c.Add("password", "Too big: expected string to have <=128 characters")
	}
	c.StringLen("full_name", r.FullName, 1, 200)
	if r.College != nil {
		c.StringLen("college", *r.College, 0, 200)
	}
	if r.GraduationYear != nil {
		c.IntRange("graduation_year", *r.GraduationYear, 2000, 2100)
	}
	if len(r.TargetTierIDs) > 10 {
		c.Add("target_company_tier_ids", "Too big: expected array to have <=10 items")
	}
	c.UUIDs("target_company_tier_ids", r.TargetTierIDs)
	return c.Err()
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (r *loginRequest) Validate() error {
	c := validate.New()
	if !validate.IsEmail(r.Email) {
		c.Add("email", "Invalid email address")
	}
	if r.Password == "" {
		c.Add("password", "Too small: expected string to have >=1 characters")
	}
	return c.Err()
}

func dedupe(in []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func (h *Handler) client(r *http.Request) ClientInfo {
	return ClientInfo{IP: httpx.ClientIP(r, h.hops), UserAgent: r.UserAgent()}
}

type authResponse struct {
	User  PublicUser `json:"user"`
	Token string     `json:"token"`
}

// Register handles POST /auth/register.
func (h *Handler) Register(w http.ResponseWriter, r *http.Request) error {
	var req registerRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	res, err := h.svc.Register(r.Context(), RegisterInput{
		Email: req.Email, Password: req.Password, FullName: req.FullName,
		College: req.College, GraduationYear: req.GraduationYear, TargetTierIDs: dedupe(req.TargetTierIDs),
	}, h.client(r))
	if err != nil {
		return err
	}
	httpx.Created(w, authResponse{res.User.Public(), res.Token})
	return nil
}

// Login handles POST /auth/login.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) error {
	var req loginRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	res, err := h.svc.Login(r.Context(), req.Email, req.Password, h.client(r))
	if err != nil {
		return err
	}
	httpx.OK(w, authResponse{res.User.Public(), res.Token})
	return nil
}

// Refresh handles POST /auth/refresh: validates the session (extending it
// when due) and reports its state. Kept for clients that poll it.
func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) error {
	sess, err := h.svc.Authenticate(r.Context(), PresentedToken(r))
	if err != nil {
		return err
	}
	if sess == nil {
		return apperr.Unauthorized("No active session to refresh")
	}
	httpx.OK(w, struct {
		User      PublicUser `json:"user"`
		Token     string     `json:"token"`
		ExpiresAt time.Time  `json:"expires_at"`
	}{sess.User.Public(), sess.Token, sess.ExpiresAt})
	return nil
}

// Logout handles POST /auth/logout (idempotent).
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) error {
	if err := h.svc.Logout(r.Context(), PresentedToken(r)); err != nil {
		h.svc.log.Debug("logout on invalid session (ignored)", "err", err)
	}
	httpx.NoContent(w)
	return nil
}

// Me handles GET /auth/me (behind RequireAuth, which already loaded the session).
func (h *Handler) Me(w http.ResponseWriter, r *http.Request) error {
	sess, err := h.svc.Authenticate(r.Context(), PresentedToken(r))
	if err != nil {
		return err
	}
	if sess == nil {
		return apperr.Unauthorized("No active session")
	}
	httpx.OK(w, map[string]any{"user": sess.User.Public()})
	return nil
}
