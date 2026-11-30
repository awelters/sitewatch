package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/dbtest"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func TestRunRejectsInvalidConfiguration(t *testing.T) {
	t.Setenv("SITEWATCH_PLANET_MODE", "auto")
	assert.Equal(t, 1, run(context.Background()))
}

func TestRunRefusesLiveModeWithoutCredentials(t *testing.T) {
	t.Setenv("SITEWATCH_PLANET_MODE", "live")
	t.Setenv("SITEWATCH_PLANET_CREDENTIALS_FILE", "")
	assert.Equal(t, 1, run(context.Background()), "live mode is never entered implicitly")
}

func TestRunRefusesAnUnreadableDotenv(t *testing.T) {
	t.Setenv("SITEWATCH_DOTENV", t.TempDir()+"/missing.env")
	assert.Equal(t, 1, run(context.Background()))
}

func TestRunServesAndStopsWhenTheContextIsCanceled(t *testing.T) {
	_, dbURL := dbtest.New(t)
	addr := freeAddr(t)
	t.Setenv("SITEWATCH_DATABASE_URL", dbURL)
	t.Setenv("SITEWATCH_API_ADDR", addr)
	t.Setenv("SITEWATCH_ARTIFACT_DIR", t.TempDir())
	t.Setenv("SITEWATCH_LOG_LEVEL", "error")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := make(chan int, 1)
	go func() { exit <- run(ctx) }()

	get := func(path string) (int, string) {
		resp, err := http.Get(fmt.Sprintf("http://%s%s", addr, path)) //nolint:noctx // loopback test server
		if err != nil {
			return 0, err.Error()
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	require.Eventually(t, func() bool {
		status, _ := get("/health/ready")
		return status == 200
	}, 15*time.Second, 50*time.Millisecond, "the API becomes ready against a migrated database")

	status, body := get("/sites")
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"items":[],"nextCursor":null}`, body)
	status, _ = get("/nope")
	assert.Equal(t, 404, status)

	cancel()
	select {
	case code := <-exit:
		assert.Equal(t, 0, code, "a graceful stop exits cleanly")
	case <-time.After(15 * time.Second):
		t.Fatal("the API did not stop")
	}
	_, err := http.Get("http://" + addr + "/health/live") //nolint:noctx // the server is gone
	assert.Error(t, err, "the listener is closed")
}
