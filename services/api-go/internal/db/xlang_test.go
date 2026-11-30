package db_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
)

// Cross-language round trip, driven by tests/db/run.py:
//
//	go-write -> python-read, then python-write -> go-read, on one migrated database.
//
// SITEWATCH_XLANG_PHASE selects the phase; without it these tests skip.
const (
	xlangPhaseEnv = "SITEWATCH_XLANG_PHASE"
	xlangURLEnv   = "SITEWATCH_XLANG_DATABASE_URL"
)

type xlangFixture struct {
	SiteFixtureID string `json:"siteFixtureId"`
	Scene         struct {
		Provider          string          `json:"provider"`
		Collection        string          `json:"collection"`
		BeforeAcquiredAt  time.Time       `json:"beforeAcquiredAt"`
		AfterAcquiredAt   time.Time       `json:"afterAcquiredAt"`
		CloudCoverPercent string          `json:"cloudCoverPercent"`
		Footprint         json.RawMessage `json:"footprint"`
		Metadata          json.RawMessage `json:"metadata"`
	} `json:"scene"`
	Review struct {
		Decision string `json:"decision"`
		Note     string `json:"note"`
	} `json:"review"`
}

func xlangSetup(t *testing.T, phase string) (*pgxpool.Pool, xlangFixture, siteFixture) {
	t.Helper()
	if os.Getenv(xlangPhaseEnv) != phase {
		t.Skipf("%s != %q (run via tests/db/run.py)", xlangPhaseEnv, phase)
	}
	url := os.Getenv(xlangURLEnv)
	require.NotEmpty(t, url, "%s must be set for phase %s", xlangURLEnv, phase)
	pool, err := pgxpool.New(context.Background(), url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	raw, err := os.ReadFile(filepath.Join(fixturesDir, "..", "db", "xlang.json"))
	require.NoError(t, err)
	var fx xlangFixture
	require.NoError(t, json.Unmarshal(raw, &fx))
	return pool, fx, loadSiteFixtures(t)[fx.SiteFixtureID]
}

// TestXLangGoWrite is the Go half of "Go writes, Python reads".
func TestXLangGoWrite(t *testing.T) {
	pool, fx, site := xlangSetup(t, "go-write")
	writeXLang(t, pool, fx, site, "go")
}

// TestXLangGoRead is the Go half of "Python writes, Go reads".
func TestXLangGoRead(t *testing.T) {
	pool, fx, site := xlangSetup(t, "go-read")
	readXLang(t, pool, fx, site, "python")
}

func writeXLang(t *testing.T, pool *pgxpool.Pool, fx xlangFixture, site siteFixture, who string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	q := dbgen.New(tx)

	created, err := q.CreateSite(ctx, dbgen.CreateSiteParams{Name: "xlang-" + who, Geojson: string(site.Geometry)})
	require.NoError(t, err)

	var cover pgtype.Numeric
	require.NoError(t, cover.Scan(fx.Scene.CloudCoverPercent))
	mkScene := func(item string, at time.Time) dbgen.UpsertSceneRefRow {
		row, err := q.UpsertSceneRef(ctx, dbgen.UpsertSceneRefParams{
			Provider: fx.Scene.Provider, Collection: fx.Scene.Collection, ItemID: who + "-" + item, AcquiredAt: at,
			CloudCoverPercent: cover, Geojson: string(fx.Scene.Footprint), Metadata: fx.Scene.Metadata,
		})
		require.NoError(t, err)
		return row
	}
	before := mkScene("before", fx.Scene.BeforeAcquiredAt)
	after := mkScene("after", fx.Scene.AfterAcquiredAt)

	cmp, err := q.CreateComparison(ctx, dbgen.CreateComparisonParams{
		SiteID: created.ID, BeforeSceneID: before.ID, AfterSceneID: after.ID, IdempotencyKey: "xlang-key-" + who,
		RequestHash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", DataMode: "synthetic_demo",
		RenderParameters: []byte(`{"width":128,"height":128,"bandCombination":"true_color"}`), Provenance: []byte(`{"renderedAt":null}`),
	})
	require.NoError(t, err)
	_, err = q.CreateJob(ctx, dbgen.CreateJobParams{ComparisonID: cmp.ID, MaxAttempts: 3, RunAfter: time.Now().UTC()})
	require.NoError(t, err)
	note := fx.Review.Note
	_, err = q.CreateReview(ctx, dbgen.CreateReviewParams{ComparisonID: cmp.ID, Decision: fx.Review.Decision, Note: &note, ActorLabel: "local-demo-user"})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func readXLang(t *testing.T, pool *pgxpool.Pool, fx xlangFixture, site siteFixture, who string) {
	t.Helper()
	ctx := context.Background()
	q := dbgen.New(pool)

	cmpKey, err := q.GetComparisonByIdempotencyKey(ctx, "xlang-key-"+who)
	require.NoError(t, err, "the %s-written comparison is visible", who)
	require.Equal(t, "queued", cmpKey.State)
	cmp, err := q.GetComparison(ctx, cmpKey.ComparisonID)
	require.NoError(t, err)
	require.Equal(t, cmpKey.JobID, cmp.JobID)

	// Site: exact geometry (including the hole), order, SRID and geodesic area.
	got, err := q.GetSite(ctx, cmp.SiteID)
	require.NoError(t, err)
	require.Equal(t, "xlang-"+who, got.Name)
	require.JSONEq(t, string(site.Geometry), got.GeometryGeojson)
	var srid int
	var area float64
	require.NoError(t, pool.QueryRow(ctx, "SELECT ST_SRID(geom), ST_Area(geom::geography) FROM sites WHERE id = $1", got.ID).Scan(&srid, &area))
	require.Equal(t, 4326, srid)
	require.InDelta(t, area, got.AreaSquareMeters, 1e-6)

	// Scene: exact decimal, nested JSON, UTC instants.
	scene, err := q.GetSceneRef(ctx, cmp.BeforeSceneID)
	require.NoError(t, err)
	v, err := scene.CloudCoverPercent.Value()
	require.NoError(t, err)
	require.Equal(t, fx.Scene.CloudCoverPercent, v)
	require.JSONEq(t, string(fx.Scene.Metadata), string(scene.Metadata))
	require.True(t, scene.AcquiredAt.Equal(fx.Scene.BeforeAcquiredAt))
	require.JSONEq(t, wrapAsMulti(t, fx.Scene.Footprint), scene.FootprintGeojson)

	// Review: exact Unicode text.
	reviews, err := q.ListReviewsForComparison(ctx, dbgen.ListReviewsForComparisonParams{ComparisonID: cmp.ID, Limit: 10})
	require.NoError(t, err)
	require.Len(t, reviews, 1)
	require.Equal(t, fx.Review.Decision, reviews[0].Decision)
	require.NotNil(t, reviews[0].Note)
	require.Equal(t, fx.Review.Note, *reviews[0].Note)

	// A read-only transaction sees the same rows (consistent snapshot, no writes).
	ro, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	_, err = dbgen.New(ro).GetSite(ctx, got.ID)
	require.NoError(t, err)
	require.NoError(t, ro.Rollback(ctx))
}

// wrapAsMulti builds the MultiPolygon JSON PostGIS stores and returns for a Polygon fixture
// (the database normalises every geometry to a MultiPolygon).
func wrapAsMulti(t *testing.T, polygon json.RawMessage) string {
	t.Helper()
	var w struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	require.NoError(t, json.Unmarshal(polygon, &w))
	require.Equal(t, "Polygon", w.Type)
	return `{"type":"MultiPolygon","coordinates":[` + string(w.Coordinates) + `]}`
}
