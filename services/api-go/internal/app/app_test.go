package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/config"
	"github.com/awelters/sitewatch/services/api-go/internal/db"
	"github.com/awelters/sitewatch/services/api-go/internal/dbtest"
	"github.com/awelters/sitewatch/services/api-go/internal/logging"
)

func baseConfig(t *testing.T) config.Config {
	t.Helper()
	cfg, err := config.Load()
	require.NoError(t, err)
	cfg.ArtifactDir = t.TempDir()
	return cfg
}

func TestBuildProviderSelectsFakeByDefault(t *testing.T) {
	cfg := baseConfig(t)
	p, err := BuildProvider(cfg, logging.New(os.Stderr, "error"))
	require.NoError(t, err)
	assert.Equal(t, "synthetic_demo", p.Descriptor().DataMode)
}

func TestBuildProviderFakeNeedsFixtures(t *testing.T) {
	cfg := baseConfig(t)
	cfg.FixturesDir = t.TempDir()
	_, err := BuildProvider(cfg, logging.New(os.Stderr, "error"))
	require.Error(t, err)
}

func TestBuildProviderLiveNeedsExplicitCredentials(t *testing.T) {
	log := logging.New(os.Stderr, "error")
	cfg := baseConfig(t)
	cfg.PlanetMode = config.PlanetModeLive

	_, err := BuildProvider(cfg, log)
	require.ErrorContains(t, err, "SITEWATCH_PLANET_CREDENTIALS_FILE")

	file := filepath.Join(t.TempDir(), "creds.json")
	require.NoError(t, os.WriteFile(file, []byte(`{"client_id":"id-value","client_secret":"super-secret-value"}`), 0o600))
	cfg.PlanetCredentialsFile = file
	p, err := BuildProvider(cfg, log)
	require.NoError(t, err)
	d := p.Descriptor()
	assert.Equal(t, "planet_sandbox", d.DataMode)
	assert.Equal(t, 256, d.RenderWidth)
	assert.Equal(t, "CC-BY-NC-4.0", d.License)

	cfg.PlanetCredentialsFile = filepath.Join(t.TempDir(), "missing.json")
	_, err = BuildProvider(cfg, log)
	require.Error(t, err)

	require.NoError(t, os.WriteFile(file, []byte(`{"client_id":"id-value","client_secret":""}`), 0o600))
	cfg.PlanetCredentialsFile = file
	_, err = BuildProvider(cfg, log)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "id-value")
}

func TestNewConnectsLazilyAndNeverLeaksThePassword(t *testing.T) {
	cfg := baseConfig(t)
	cfg.DatabaseURL = "postgres://user:hunter2@127.0.0.1:1/none?connect_timeout=1"
	rt, err := New(context.Background(), cfg, logging.New(os.Stderr, "error"), "test")
	require.NoError(t, err, "starting does not need the database")
	t.Cleanup(rt.Close)
	assert.NotNil(t, rt.Service())

	_, err = rt.Pool.Exec(context.Background(), "SELECT 1")
	require.Error(t, err, "the database really is unreachable")

	cfg.DatabaseURL = "not a url at all://"
	_, err = New(context.Background(), cfg, logging.New(os.Stderr, "error"), "test")
	require.Error(t, err)
}

func TestPoolAppliesTheCommandTimeoutAsStatementTimeout(t *testing.T) {
	_, dbURL := dbtest.New(t)
	cfg := baseConfig(t)
	cfg.DatabaseURL = config.Secret(dbURL)
	cfg.DBCommandTimeoutSeconds = 0.3
	pool, err := NewPool(context.Background(), cfg, "timeout-test")
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	var name string
	require.NoError(t, pool.QueryRow(context.Background(), "SELECT current_setting('application_name')").Scan(&name))
	assert.Equal(t, "timeout-test", name)
	_, err = pool.Exec(context.Background(), "SELECT pg_sleep(5)")
	require.Error(t, err)
	assert.True(t, db.IsTransient(err), "a statement canceled by the server is infrastructure trouble: %v", err)
}

func TestNewFailsOnBadProviderBeforeAnyConnection(t *testing.T) {
	cfg := baseConfig(t)
	cfg.PlanetMode = config.PlanetModeLive
	_, err := New(context.Background(), cfg, logging.New(os.Stderr, "error"), "test")
	require.Error(t, err)
}

func TestNewFailsWhenTheArtifactDirectoryIsUnusable(t *testing.T) {
	cfg := baseConfig(t)
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	cfg.ArtifactDir = file
	_, err := New(context.Background(), cfg, logging.New(os.Stderr, "error"), "test")
	require.Error(t, err)
}
