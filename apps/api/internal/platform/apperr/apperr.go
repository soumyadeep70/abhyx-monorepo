// Package apperr defines the application's error taxonomy. Services return
// these; the HTTP layer turns them into the { "error": { message, details } }
// envelope. Keeping them transport-agnostic (a status is just a number) lets
// every layer share one vocabulary.
package apperr

import (
	"errors"
	"net/http"
)

// Error is an expected, client-meaningful failure.
type Error struct {
	Status  int
	Message string
	Details any
	cause   error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.cause }

// WithCause attaches the underlying error for logging without exposing it.
func (e *Error) WithCause(err error) *Error { c := *e; c.cause = err; return &c }

// New builds an Error with an arbitrary status.
func New(status int, message string, details ...any) *Error {
	e := &Error{Status: status, Message: message}
	if len(details) > 0 {
		e.Details = details[0]
	}
	return e
}

func BadRequest(msg string, details ...any) *Error {
	return New(http.StatusBadRequest, msg, details...)
}
func Unauthorized(msg ...string) *Error {
	return New(http.StatusUnauthorized, first(msg, "Unauthorized"))
}
func Forbidden(msg ...string) *Error             { return New(http.StatusForbidden, first(msg, "Forbidden")) }
func NotFound(msg ...string) *Error              { return New(http.StatusNotFound, first(msg, "Not found")) }
func Conflict(msg string, details ...any) *Error { return New(http.StatusConflict, msg, details...) }
func TooManyRequests(msg ...string) *Error {
	return New(http.StatusTooManyRequests, first(msg, "Too many requests"))
}
func Internal(msg ...string) *Error {
	return New(http.StatusInternalServerError, first(msg, "Internal server error"))
}
func BadGateway(msg string, details ...any) *Error {
	return New(http.StatusBadGateway, msg, details...)
}

func first(s []string, def string) string {
	if len(s) > 0 {
		return s[0]
	}
	return def
}

// ValidationError carries per-field messages, shaped like zod's flatten().
type ValidationError struct {
	FormErrors  []string            `json:"formErrors"`
	FieldErrors map[string][]string `json:"fieldErrors"`
}

func (v *ValidationError) Error() string { return "Validation failed" }

// As is a small convenience wrapper around errors.As for *Error.
func As(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
