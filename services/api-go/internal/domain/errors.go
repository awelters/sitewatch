package domain

import "fmt"

// Code is a stable, machine-readable error code (the ProblemCode enum of the API contract).
type Code string

// Problem codes of the contract.
const (
	CodeValidationFailed    Code = "validation_failed"
	CodeNotFound            Code = "not_found"
	CodeConflict            Code = "conflict"
	CodeIdempotencyConflict Code = "idempotency_conflict"
	CodeUpstreamDenied      Code = "upstream_denied"
	CodeUpstreamRateLimited Code = "upstream_rate_limited"
	CodeUpstreamTimeout     Code = "upstream_timeout"
	CodeUpstreamUnavailable Code = "upstream_unavailable"
	CodeUnavailable         Code = "unavailable"
	CodeInternal            Code = "internal_error"
)

// FieldIssue is one invalid input location: an RFC 6901 pointer into the body, or a bare
// parameter/header name.
type FieldIssue struct {
	Pointer string
	Message string
}

// Error is an application error with its HTTP representation. Handlers return it; the HTTP layer
// writes it as application/problem+json.
type Error struct {
	Status     int
	Code       Code
	Detail     string
	Issues     []FieldIssue
	RetryAfter *int
	Allow      []string
}

func (e *Error) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Detail)
	}
	return string(e.Code)
}

// ValidationFailed is a 400 with optional per-field issues.
func ValidationFailed(detail string, issues ...FieldIssue) *Error {
	if detail == "" {
		detail = "The request is invalid."
	}
	return &Error{Status: 400, Code: CodeValidationFailed, Detail: detail, Issues: issues}
}

// FieldError is a 400 with a single issue.
func FieldError(pointer, message string) *Error {
	return ValidationFailed("", FieldIssue{Pointer: pointer, Message: message})
}

// NotFound is a 404 naming the missing thing.
func NotFound(what string) *Error {
	return &Error{Status: 404, Code: CodeNotFound, Detail: what + " was not found."}
}

// Unavailable is a retryable 503 for a failed dependency.
func Unavailable() *Error {
	retry := 5
	return &Error{
		Status:     503,
		Code:       CodeUnavailable,
		Detail:     "A dependency is temporarily unavailable.",
		RetryAfter: &retry,
	}
}

// Internal is a safe 500; details only go to the log.
func Internal() *Error {
	return &Error{Status: 500, Code: CodeInternal, Detail: "An unexpected error occurred."}
}

// IdempotencyConflict is the 409 for a reused key with a different request.
func IdempotencyConflict() *Error {
	return &Error{
		Status: 409,
		Code:   CodeIdempotencyConflict,
		Detail: "This Idempotency-Key was already used with a different request.",
	}
}
