// Package apperr holds the errors services return. web.Fail turns them into
// the one JSON error format; any other error is a 500 without details.
package apperr

import "net/http"

type Error struct {
	Status  int
	Code    string            // stable, for the frontend
	Message string            // shown to the user
	Fields  map[string]string // field -> what is wrong with it
}

func (e *Error) Error() string { return e.Message }

func Invalid(msg string) *Error { return &Error{http.StatusBadRequest, "invalid", msg, nil} }

// InvalidFields is a validation error with one message per bad field.
func InvalidFields(fields map[string]string) *Error {
	return &Error{http.StatusBadRequest, "validation", "some fields are not valid", fields}
}

func Unauthorized(msg string) *Error {
	return &Error{http.StatusUnauthorized, "unauthorized", msg, nil}
}
func Forbidden(msg string) *Error { return &Error{http.StatusForbidden, "forbidden", msg, nil} }
func NotFound(what string) *Error {
	return &Error{http.StatusNotFound, "not_found", what + " not found", nil}
}
func Conflict(msg string) *Error { return &Error{http.StatusConflict, "conflict", msg, nil} }
func TooMany(msg string) *Error {
	return &Error{http.StatusTooManyRequests, "too_many_requests", msg, nil}
}
func Unavailable(msg string) *Error {
	return &Error{http.StatusServiceUnavailable, "unavailable", msg, nil}
}
