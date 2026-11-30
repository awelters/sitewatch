package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/logging"
	"github.com/awelters/sitewatch/services/api-go/internal/service"
)

const problemMediaType = "application/problem+json"

var titles = map[domain.Code]string{
	domain.CodeValidationFailed:    "Validation failed",
	domain.CodeNotFound:            "Not found",
	domain.CodeConflict:            "Conflict",
	domain.CodeIdempotencyConflict: "Idempotency key reused with a different request",
	domain.CodeUpstreamDenied:      "Imagery provider denied access",
	domain.CodeUpstreamRateLimited: "Imagery provider rate limit reached",
	domain.CodeUpstreamTimeout:     "Imagery provider timed out",
	domain.CodeUpstreamUnavailable: "Imagery provider unavailable",
	domain.CodeUnavailable:         "Service temporarily unavailable",
	domain.CodeInternal:            "Internal error",
}

type requestIDKey struct{}

func requestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// problemBody builds the RFC 9457 body for an application error.
func problemBody(e *domain.Error, requestID, instance string) apigen.Problem {
	p := apigen.Problem{
		Type:              "about:blank",
		Title:             titles[e.Code],
		Status:            e.Status,
		Code:              apigen.ProblemCode(e.Code),
		RequestId:         requestID,
		RetryAfterSeconds: e.RetryAfter,
	}
	if e.Detail != "" {
		d := truncate(e.Detail, 1000)
		p.Detail = &d
	}
	if instance != "" {
		i := truncate(instance, 500)
		p.Instance = &i
	}
	if len(e.Issues) > 0 {
		issues := e.Issues
		if len(issues) > 50 {
			issues = issues[:50]
		}
		list := make([]apigen.FieldError, 0, len(issues))
		for _, issue := range issues {
			list = append(list, apigen.FieldError{Pointer: truncate(issue.Pointer, 256), Message: truncate(issue.Message, 500)})
		}
		p.Errors = &list
	}
	return p
}

// writeProblem writes an application/problem+json response whose status equals the HTTP status.
func writeProblem(w http.ResponseWriter, r *http.Request, e *domain.Error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(problemBody(e, requestIDFrom(r.Context()), r.URL.Path)); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", problemMediaType)
	if e.RetryAfter != nil {
		h.Set("Retry-After", strconv.Itoa(*e.RetryAfter))
	}
	if len(e.Allow) > 0 {
		h.Set("Allow", strings.Join(e.Allow, ", "))
	}
	w.WriteHeader(e.Status)
	_, _ = w.Write(bytes.TrimRight(buf.Bytes(), "\n"))
}

// responseError answers with the error a handler returned: domain errors as they are, dependency
// outages as a retryable 503, everything else as a safe 500 (details only go to the log).
func responseError(w http.ResponseWriter, r *http.Request, err error) {
	e := service.Classify(err)
	var appErr *domain.Error
	if !errors.As(err, &appErr) {
		logging.FromContext(r.Context()).Log(r.Context(), levelFor(e), "unhandled_error", slog.Any("error", err))
	}
	writeProblem(w, r, e)
}

func levelFor(e *domain.Error) slog.Level {
	if e.Status >= 500 && e.Code == domain.CodeInternal {
		return slog.LevelError
	}
	return slog.LevelWarn
}

// requestError answers a body the strict handler could not decode. The guard validates first, so
// this is a last line of defense.
func requestError(w http.ResponseWriter, r *http.Request, _ error) {
	writeProblem(w, r, domain.ValidationFailed("The request body is invalid."))
}

// paramError answers a path, query or header parameter the generated wrapper could not bind.
func paramError(w http.ResponseWriter, r *http.Request, err error) {
	var (
		invalid  *apigen.InvalidParamFormatError
		required *apigen.RequiredParamError
		header   *apigen.RequiredHeaderError
		many     *apigen.TooManyValuesForParamError
	)
	switch {
	case errors.As(err, &invalid):
		writeProblem(w, r, domain.FieldError(invalid.ParamName, invalid.ParamName+" is invalid"))
	case errors.As(err, &required):
		writeProblem(w, r, domain.FieldError(required.ParamName, required.ParamName+" is required"))
	case errors.As(err, &header):
		writeProblem(w, r, domain.FieldError(header.ParamName, header.ParamName+" is required"))
	case errors.As(err, &many):
		writeProblem(w, r, domain.FieldError(many.ParamName, many.ParamName+" must be sent once"))
	default:
		writeProblem(w, r, domain.ValidationFailed("The request is invalid."))
	}
}
