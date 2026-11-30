package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func logLine(t *testing.T, fn func(l *slog.Logger)) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	fn(New(&buf, "info"))
	var line map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line), buf.String())
	return line
}

func TestSensitiveKeysAreRedacted(t *testing.T) {
	line := logLine(t, func(l *slog.Logger) {
		l.Info("x", "authorization", "Bearer abc", "Client_Secret", "s", "access_token", "t", "database_url", "postgres://u:p@h/db",
			"X-Signature", "sig", "password", "p", "api-key", "k", "cookie", "c", "job_id", "keep-me")
	})
	for _, key := range []string{"authorization", "Client_Secret", "access_token", "database_url", "X-Signature", "password", "api-key", "cookie"} {
		assert.Equal(t, Redacted, line[key], key)
	}
	assert.Equal(t, "keep-me", line["job_id"])
}

func TestValuesAreScrubbed(t *testing.T) {
	cases := map[string]string{
		"calling with Authorization: Bearer abc.DEF-123 now":                      "Bearer " + Redacted,
		"Basic dXNlcjpwYXNzd29yZA== sent":                                         "Basic " + Redacted,
		"GET https://x.example/a?X-Amz-Signature=deadbeef&ok=1":                   "X-Amz-Signature=" + Redacted,
		"GET https://x.example/a?token=abc123&ok=1":                               "token=" + Redacted,
		"dial postgresql://sitewatch:sitewatch-dev-only@127.0.0.1:5432/db failed": "postgresql://sitewatch:" + Redacted + "@127.0.0.1",
		"https://s.example/o?client_secret=zzz":                                   "client_secret=" + Redacted,
	}
	for in, want := range cases {
		got := Scrub(in)
		assert.Contains(t, got, want, in)
		for _, secret := range []string{"abc.DEF-123", "dXNlcjpwYXNzd29yZA", "deadbeef", "abc123", "sitewatch-dev-only", "zzz"} {
			assert.NotContains(t, got, secret, in)
		}
	}
	assert.Equal(t, "plain text", Scrub("plain text"))
}

func TestErrorsAreScrubbedToo(t *testing.T) {
	line := logLine(t, func(l *slog.Logger) {
		l.Error("failed", "error", errors.New("connect postgres://u:hunter2@db/x refused"))
	})
	assert.NotContains(t, line["error"], "hunter2")
	assert.Contains(t, line["error"], "refused")
}

func TestLevelsAndContext(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, "warn")
	l.Info("hidden")
	l.Warn("shown")
	assert.NotContains(t, buf.String(), "hidden")
	assert.Contains(t, buf.String(), "shown")

	buf.Reset()
	fallback := New(&buf, "bogus-level") // unknown levels fall back to info
	fallback.Info("visible")
	assert.Contains(t, buf.String(), "visible")

	var ctxBuf bytes.Buffer
	ctx := WithContext(context.Background(), New(&ctxBuf, "info").With("request_id", "r-1"))
	FromContext(ctx).Info("with id")
	assert.Contains(t, ctxBuf.String(), `"request_id":"r-1"`)
	assert.Equal(t, slog.Default(), FromContext(context.Background()))
}
