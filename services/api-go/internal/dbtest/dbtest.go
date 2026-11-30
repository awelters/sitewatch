// Package dbtest gives integration tests an isolated, migrated PostGIS database. It is imported by
// test files only. Tests need a real PostGIS server: scripts/run_db_tests.py (or tests/db/run.py)
// starts the pinned image and sets SITEWATCH_TEST_DATABASE_URL to its admin URL, for example
// postgres://postgres:...@127.0.0.1:PORT/postgres. Without it the tests skip with an explicit
// message; SQLite is never a substitute for spatial tests.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// AdminURLEnv names the variable holding the admin URL of a PostGIS server.
const AdminURLEnv = "SITEWATCH_TEST_DATABASE_URL"

// AdminURL returns the admin URL or skips the test.
func AdminURL(t testing.TB) string {
	t.Helper()
	u := os.Getenv(AdminURLEnv)
	if u == "" {
		t.Skipf("%s is not set; run scripts/run_db_tests.py to start PostGIS", AdminURLEnv)
	}
	return u
}

// RepoRoot walks up from the working directory to the repository root.
func RepoRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "contracts", "db", "migrations")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "repository root not found")
		dir = parent
	}
}

func randomName(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// New creates an isolated database on the test server, applies every migration with Goose (the
// single migration owner) and returns a pool and the database URL. The database is dropped when
// the test ends.
func New(t testing.TB) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	admin := AdminURL(t)
	conn, err := pgx.Connect(ctx, admin)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })

	name := randomName("t_")
	_, err = conn.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})

	u, err := url.Parse(admin)
	require.NoError(t, err)
	u.Path = "/" + name
	dbURL := u.String()

	cfg, err := pgx.ParseConfig(dbURL)
	require.NoError(t, err)
	sqlDB := stdlib.OpenDB(*cfg)
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB,
		os.DirFS(filepath.Join(RepoRoot(t), "contracts", "db", "migrations")))
	require.NoError(t, err)
	_, err = provider.Up(ctx)
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())

	pool, err := pgxpool.New(ctx, dbURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, dbURL
}

// FixturesDir is the repository's fixtures/planet directory.
func FixturesDir(t testing.TB) string {
	t.Helper()
	return filepath.Join(RepoRoot(t), "fixtures", "planet")
}
