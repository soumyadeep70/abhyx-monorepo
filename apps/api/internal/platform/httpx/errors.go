package httpx

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

type envelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// WriteError maps any error onto the { error: { message, details } } envelope.
// Postgres integrity errors become 4xx; everything unexpected is a generic 500
// that never leaks internals.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var ve *apperr.ValidationError
	if errors.As(err, &ve) {
		JSON(w, http.StatusBadRequest, envelope{errorBody{"Validation failed", ve}})
		return
	}

	var ae *apperr.Error
	if errors.As(err, &ae) {
		if ae.Status >= 500 {
			slog.Error("api error (5xx)", "err", err, "cause", ae.Unwrap(), "path", r.URL.Path)
		}
		JSON(w, ae.Status, envelope{errorBody{ae.Message, ae.Details}})
		return
	}

	if pe, ok := db.PgError(err); ok {
		switch pe.Code {
		case "23505":
			JSON(w, http.StatusConflict, envelope{errorBody{"Duplicate resource", pe.Detail}})
			return
		case "23503":
			JSON(w, http.StatusConflict, envelope{errorBody{"Referenced resource does not exist", pe.Detail}})
			return
		case "22P02":
			// Malformed uuid/enum literal reaching Postgres: client input, not a server fault.
			JSON(w, http.StatusBadRequest, envelope{errorBody{Message: "Malformed identifier or value"}})
			return
		case "23514":
			JSON(w, http.StatusBadRequest, envelope{errorBody{"Value violates a database constraint", pe.Detail}})
			return
		}
	}

	slog.Error("unhandled error", "err", err, "path", r.URL.Path, "method", r.Method)
	JSON(w, http.StatusInternalServerError, envelope{errorBody{Message: "Internal server error"}})
}

// NotFound is the catch-all for unmatched routes.
func NotFound(w http.ResponseWriter, r *http.Request) {
	JSON(w, http.StatusNotFound, envelope{errorBody{Message: "Route not found: " + r.Method + " " + r.URL.RequestURI()}})
}

// HandlerFunc is an http handler that may fail; failures flow through WriteError.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

func (h HandlerFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h(w, r); err != nil {
		WriteError(w, r, err)
	}
}

// WriteMessage writes a plain error envelope with the given status.
func WriteMessage(w http.ResponseWriter, status int, msg string) {
	JSON(w, status, envelope{errorBody{Message: msg}})
}
