package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLoadDefaultsToFakeMode(t *testing.T) {
	t.Setenv("SITEWATCH_PLANET_MODE", "")
	c, err := Load()
	require.NoError(t, err)
	require.Equal(t, PlanetModeFake, c.PlanetMode)
}

func TestLoadRejectsUnknownMode(t *testing.T) {
	t.Setenv("SITEWATCH_PLANET_MODE", "auto")
	_, err := Load()
	require.Error(t, err)
}

func TestDatabaseURLIsRedactedWhenFormatted(t *testing.T) {
	c, err := Load()
	require.NoError(t, err)
	require.NotContains(t, fmt.Sprintf("%v %+v", c, c), "sitewatch-dev-only")
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load()
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:8000", c.APIAddr)
	require.Equal(t, "info", c.LogLevel)
	require.Equal(t, 3, c.JobMaxAttempts)
	require.Equal(t, 10, c.DBPoolMaxSize)
	require.Equal(t, 20*time.Second, Seconds(c.DBCommandTimeoutSeconds))
	require.Equal(t, 60*time.Second, Seconds(c.WorkerLeaseSeconds))
	require.Equal(t, 20*time.Second, Seconds(c.WorkerHeartbeatSeconds))
	require.Zero(t, c.WorkerRetryBackoffSeconds, "zero selects the mode default")
	require.Empty(t, c.PlanetCredentialsFile)
}

func TestLoadReadsOverrides(t *testing.T) {
	t.Setenv("SITEWATCH_API_ADDR", "0.0.0.0:9000")
	t.Setenv("SITEWATCH_WORKER_LEASE_SECONDS", "30")
	t.Setenv("SITEWATCH_WORKER_HEARTBEAT_SECONDS", "0.5")
	t.Setenv("SITEWATCH_WORKER_RETRY_BACKOFF_SECONDS", "0.25")
	t.Setenv("SITEWATCH_LOG_LEVEL", "debug")
	c, err := Load()
	require.NoError(t, err)
	require.Equal(t, "0.0.0.0:9000", c.APIAddr)
	require.Equal(t, 500*time.Millisecond, Seconds(c.WorkerHeartbeatSeconds))
	require.Equal(t, 250*time.Millisecond, Seconds(c.WorkerRetryBackoffSeconds))
	require.Equal(t, "debug", c.LogLevel)
}

func TestLoadRejectsInvalidSettings(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"heartbeat not shorter than lease": {"SITEWATCH_WORKER_HEARTBEAT_SECONDS": "60"},
		"zero poll interval":               {"SITEWATCH_WORKER_POLL_INTERVAL_SECONDS": "0"},
		"zero command timeout":             {"SITEWATCH_DB_COMMAND_TIMEOUT_SECONDS": "0"},
		"negative grace":                   {"SITEWATCH_WORKER_SHUTDOWN_GRACE_SECONDS": "-1"},
		"pool too large":                   {"SITEWATCH_DB_POOL_MAX_SIZE": "101"},
		"zero attempts":                    {"SITEWATCH_JOB_MAX_ATTEMPTS": "0"},
		"too many attempts":                {"SITEWATCH_JOB_MAX_ATTEMPTS": "21"},
		"bad log level":                    {"SITEWATCH_LOG_LEVEL": "verbose"},
		"tiny render size":                 {"SITEWATCH_LIVE_RENDER_PIXELS": "8"},
		"zero search pages":                {"SITEWATCH_LIVE_MAX_SEARCH_PAGES": "0"},
		"not a number":                     {"SITEWATCH_WORKER_LEASE_SECONDS": "soon"},
	} {
		for k, v := range env {
			t.Setenv(k, v)
		}
		_, err := Load()
		require.Error(t, err, name)
		for k := range env {
			t.Setenv(k, "")
		}
	}
}

func TestDotenvIsOptInAndNeverOverrides(t *testing.T) {
	t.Setenv(DotenvVar, "")
	require.NoError(t, LoadDotenv(), "no flag, no file access")

	path := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(path, []byte("SITEWATCH_TEST_DOTENV_A=from-file\nSITEWATCH_TEST_DOTENV_B=from-file\n"), 0o600))
	t.Setenv(DotenvVar, path)
	t.Setenv("SITEWATCH_TEST_DOTENV_B", "from-process")
	require.NoError(t, LoadDotenv())
	t.Cleanup(func() { _ = os.Unsetenv("SITEWATCH_TEST_DOTENV_A") })
	require.Equal(t, "from-file", os.Getenv("SITEWATCH_TEST_DOTENV_A"))
	require.Equal(t, "from-process", os.Getenv("SITEWATCH_TEST_DOTENV_B"), "the process environment wins")

	t.Setenv(DotenvVar, filepath.Join(t.TempDir(), "missing.env"))
	require.Error(t, LoadDotenv())
}
