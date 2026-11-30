package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/logging"
)

// statusRecorder tracks whether and how the response started.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	if err != nil {
		return n, fmt.Errorf("write response: %w", err)
	}
	return n, nil
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// requestContext assigns the request id (echoing a valid single X-Request-Id), bounds the request
// with a deadline, logs one line per request and turns a panic into a safe 500.
func requestContext(log *slog.Logger, timeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := newRequestID()
			if values := r.Header.Values("X-Request-Id"); len(values) == 1 && ValidRequestID(values[0]) {
				id = values[0]
			}
			w.Header().Set("X-Request-Id", id)
			rl := log.With("request_id", id)
			ctx := context.WithValue(r.Context(), requestIDKey{}, id)
			ctx = logging.WithContext(ctx, rl)
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			rec := &statusRecorder{ResponseWriter: w}
			begun := time.Now()
			defer func() {
				if p := recover(); p != nil {
					if p == http.ErrAbortHandler { //nolint:errorlint // sentinel panic value, not an error chain
						panic(p)
					}
					rl.Error("panic", "panic_type", fmt.Sprintf("%T", p))
					if rec.status == 0 {
						writeProblem(rec, r.WithContext(ctx), domain.Internal())
					}
				}
				rl.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status,
					"duration_ms", float64(time.Since(begun).Microseconds())/1000)
			}()
			next.ServeHTTP(rec, r.WithContext(ctx))
		})
	}
}
