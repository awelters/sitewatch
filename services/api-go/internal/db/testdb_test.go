package db_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// These tests need a real PostGIS server. tests/db/run.py starts the pinned image and sets
// SITEWATCH_TEST_DATABASE_URL (an admin URL such as postgres://postgres:...@127.0.0.1:PORT/postgres).
// Without it the tests skip with an explicit message; SQLite is never a substitute for spatial tests.
const adminURLEnv = "SITEWATCH_TEST_DATABASE_URL"

var (
	migrationsDir = filepath.Join("..", "..", "..", "..", "contracts", "db", "migrations")
	fixturesDir   = filepath.Join("..", "..", "..", "..", "fixtures", "planet")
)

func adminURL(t testing.TB) string {
	t.Helper()
	u := os.Getenv(adminURLEnv)
	if u == "" {
		t.Skipf("%s is not set; run tests/db/run.py to start PostGIS", adminURLEnv)
	}
	return u
}

func randomName(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func newGoose(t testing.TB, cfg *pgx.ConnConfig) *goose.Provider {
	t.Helper()
	sqlDB := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, os.DirFS(migrationsDir))
	require.NoError(t, err)
	return p
}

// newDatabase creates an isolated database on the test server and applies migrations up to
// `upTo` (0 = all) with Goose, the single migration owner. It returns a pool and the database URL.
func newDatabase(t testing.TB, upTo int64) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close(ctx) })

	name := randomName("t_")
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), adminURL(t))
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})

	u, err := url.Parse(adminURL(t))
	require.NoError(t, err)
	u.Path = "/" + name
	dbURL := u.String()
	cfg, err := pgx.ParseConfig(dbURL)
	require.NoError(t, err)
	p := newGoose(t, cfg)
	if upTo == 0 {
		_, err = p.Up(ctx)
	} else {
		_, err = p.UpTo(ctx, upTo)
	}
	require.NoError(t, err)

	pool, err := pgxpool.New(ctx, dbURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, dbURL
}

type siteFixture struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Expected string          `json:"expected"`
	Reason   string          `json:"reason"`
	Geometry json.RawMessage `json:"geometry"`
}

func loadSiteFixtures(t testing.TB) map[string]siteFixture {
	t.Helper()
	raw, err := fs.ReadFile(os.DirFS(fixturesDir), "sites.json")
	require.NoError(t, err)
	var doc struct {
		Sites []siteFixture `json:"sites"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	out := make(map[string]siteFixture, len(doc.Sites))
	for _, s := range doc.Sites {
		out[s.ID] = s
	}
	return out
}

func fixedTime(sec int) time.Time {
	return time.Date(2026, 11, 25, 12, 0, sec, 0, time.UTC)
}

func jsonUnmarshal(s string, v any) error {
	return json.Unmarshal([]byte(s), v)
}
