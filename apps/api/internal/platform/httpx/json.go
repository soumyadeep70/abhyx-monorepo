// Package httpx holds the HTTP plumbing shared by every feature package:
// JSON helpers, the error envelope, and the middleware stack.
package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
)

// MaxJSONBody mirrors express.json({ limit: '2mb' }).
const MaxJSONBody = 2 << 20

// JSON writes v with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, `{"error":{"message":"Internal server error"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// OK writes 200.
func OK(w http.ResponseWriter, v any) { JSON(w, http.StatusOK, v) }

// Created writes 201.
func Created(w http.ResponseWriter, v any) { JSON(w, http.StatusCreated, v) }

// NoContent writes 204.
func NoContent(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }

// Validator is implemented by request DTOs.
type Validator interface{ Validate() error }

// DecodeJSON reads a JSON object body into dst and runs dst.Validate().
// An empty body decodes as {} so required-field errors read naturally.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst Validator) error {
	r.Body = http.MaxBytesReader(w, r.Body, MaxJSONBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return apperr.New(http.StatusRequestEntityTooLarge, "Request body too large")
		}
		return apperr.BadRequest("Could not read request body")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	if !strings.Contains(r.Header.Get("Content-Type"), "json") && len(raw) > 2 {
		// express.json() ignores other content types, leaving an empty body, which then fails validation.
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(dst); err != nil {
		var ute *json.UnmarshalTypeError
		var se *json.SyntaxError
		switch {
		case errors.As(err, &ute):
			field := ute.Field
			if field == "" {
				field = "body"
			}
			return &apperr.ValidationError{
				FormErrors:  []string{},
				FieldErrors: map[string][]string{field: {"Invalid input: expected " + ute.Type.String() + ", received " + ute.Value}},
			}
		case errors.As(err, &se), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
			return apperr.BadRequest("Invalid JSON body")
		default:
			return apperr.BadRequest("Invalid JSON body")
		}
	}
	return dst.Validate()
}
