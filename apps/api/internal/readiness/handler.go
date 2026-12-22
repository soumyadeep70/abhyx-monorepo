package readiness

import (
	"net/http"

	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
)

// Handler serves /readiness/*.
type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) error {
	p, err := h.svc.Profile(r.Context(), r.PathValue("userId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"readiness": p})
	return nil
}

func (h *Handler) Recompute(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("userId")
	if err := h.svc.RecomputeAll(r.Context(), id, Manual); err != nil {
		return err
	}
	return h.Get(w, r)
}

func (h *Handler) History(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.svc.History(r.Context(), r.PathValue("userId"), r.PathValue("tierId"))
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"history": rows})
	return nil
}

func (h *Handler) Insights(w http.ResponseWriter, r *http.Request) error {
	raw, err := h.svc.Insights(r.Context(), r.PathValue("userId"), r.PathValue("tierId"))
	if err != nil {
		return err
	}
	// `null` when nothing is cached yet (no significant score change has occurred).
	httpx.OK(w, map[string]any{"insights": raw})
	return nil
}
