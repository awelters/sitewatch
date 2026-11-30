// Package logging builds the JSON slog logger: request and job context, and redaction of
// credentials, authorization material, signed URLs and database passwords.
package logging

import (
	"context"
	"io"
	"log/slog"
	"regexp"
	"strings"
)

// Redacted replaces sensitive values.
const Redacted = "[redacted]"

var sensitiveKey = regexp.MustCompile(`(?i)authorization|cookie|token|secret|password|passwd|api[_-]?key|credential|database_url|signature`)

var scrubbers = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`), "Bearer " + Redacted},
	{regexp.MustCompile(`(?i)\bbasic\s+[A-Za-z0-9+/=]{8,}`), "Basic " + Redacted},
	{
		regexp.MustCompile(`(?i)([?&;](?:x-amz-[a-z-]+|x-goog-[a-z-]+|sig|signature|token|access_token|client_secret|api_key|apikey|key|se|sp|sv|sr)=)[^&#\s"']*`),
		"${1}" + Redacted,
	},
	{regexp.MustCompile(`(?i)(postgres(?:ql)?://[^:/\s@]+:)[^@\s]+@`), "${1}" + Redacted + "@"},
	{regexp.MustCompile(`(?i)\b(password|passwd|secret|api[_-]?key|client_secret|access_token)(\s*[=:]\s*)[^\s&;,"']+`), "${1}${2}" + Redacted},
}

// Scrub removes bearer tokens, signed-URL parameters and DSN passwords from free text.
func Scrub(s string) string {
	for _, sc := range scrubbers {
		s = sc.pattern.ReplaceAllString(s, sc.replacement)
	}
	return s
}

func replaceAttr(_ []string, a slog.Attr) slog.Attr {
	if sensitiveKey.MatchString(a.Key) {
		return slog.String(a.Key, Redacted)
	}
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, Scrub(a.Value.String()))
	case slog.KindAny:
		if err, ok := a.Value.Any().(error); ok {
			return slog.String(a.Key, Scrub(err.Error()))
		}
	default:
	}
	return a
}

// New returns a JSON logger at the given level (debug, info, warn, error).
func New(w io.Writer, level string) *slog.Logger {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(strings.ToUpper(level))); err != nil {
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lv, ReplaceAttr: replaceAttr}))
}

type ctxKey struct{}

// WithContext stores a logger (typically carrying request_id) in the context.
func WithContext(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, ctxKey{}, l)
}

// FromContext returns the context's logger, or the default one.
func FromContext(ctx context.Context) *slog.Logger { return FromContextOr(ctx, slog.Default()) }

// FromContextOr returns the context's logger (typically carrying a request id), or the fallback.
func FromContextOr(ctx context.Context, fallback *slog.Logger) *slog.Logger {
	if l, ok := ctx.Value(ctxKey{}).(*slog.Logger); ok {
		return l
	}
	return fallback
}
