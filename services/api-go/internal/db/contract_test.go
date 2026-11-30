package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
)

// SQLSTATE codes asserted below.
const (
	sqlstateCheckViolation   = "23514"
	sqlstateUniqueViolation  = "23505"
	sqlstateObjectNotInState = "55000" // reviews are append-only
)

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func createSite(t *testing.T, q *dbgen.Queries, name, geojson string) dbgen.CreateSiteRow {
	t.Helper()
	row, err := q.CreateSite(context.Background(), dbgen.CreateSiteParams{Name: name, Geojson: geojson})
	require.NoError(t, err)
	return row
}

func TestSiteRoundTripPreservesOrderSRIDAndArea(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	fx := loadSiteFixtures(t)["polygon-valid"]

	row := createSite(t, q, fx.Name, string(fx.Geometry))

	var got struct {
		Type        string          `json:"type"`
		Coordinates [][][][]float64 `json:"coordinates"`
	}
	require.NoError(t, jsonUnmarshal(row.GeometryGeojson, &got))
	require.Equal(t, "MultiPolygon", got.Type, "a Polygon is stored as a one-polygon MultiPolygon")
	require.Equal(t, []float64{-93.305, 44.947}, got.Coordinates[0][0][0], "longitude first, then latitude")
	require.Nil(t, row.Description, "description was not supplied: NULL, not empty string")
	require.Greater(t, row.AreaSquareMeters, 500_000.0, "~0.01deg x 0.006deg is about 0.5 km2 geodesically")
	require.Less(t, row.AreaSquareMeters, 600_000.0)

	var srid int
	require.NoError(t, pool.QueryRow(context.Background(),
		"SELECT ST_SRID(geom) FROM sites WHERE id = $1", row.ID).Scan(&srid))
	require.Equal(t, 4326, srid)
}

func TestInvalidAndUnsupportedGeometryIsRejectedByTheDatabase(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	fixtures := loadSiteFixtures(t)

	rejected := map[string]string{
		"polygon-self-intersecting": sqlstateCheckViolation, // sites_geom_valid
		"polygon-out-of-range":      sqlstateCheckViolation, // sites_geom_range
	}
	for id, wantCode := range rejected {
		_, err := q.CreateSite(context.Background(), dbgen.CreateSiteParams{Name: id, Geojson: string(fixtures[id].Geometry)})
		require.Error(t, err, id)
		require.Equal(t, wantCode, pgCode(err), id)
	}

	// Rejected by PostGIS before the constraint runs (different SQLSTATE, still an error).
	for _, id := range []string{"polygon-unclosed-ring", "polygon-3d"} {
		_, err := q.CreateSite(context.Background(), dbgen.CreateSiteParams{Name: id, Geojson: string(fixtures[id].Geometry)})
		require.Error(t, err, id)
	}

	// Documented boundary: an antimeridian-spanning ring is a VALID planar polygon, and a small one
	// also passes the database's area rule, so the database accepts it. The API layer must reject it
	// (a ring edge whose consecutive longitudes differ by more than 180 degrees).
	smallAnti := `{"type":"Polygon","coordinates":[[[179.95,10],[-179.95,10],[-179.95,10.05],[179.95,10.05],[179.95,10]]]}`
	_, err := q.CreateSite(context.Background(), dbgen.CreateSiteParams{Name: "antimeridian", Geojson: smallAnti})
	require.NoError(t, err, "antimeridian shapes are an application-level rule, not a database constraint")

	// The larger fixture ring (about 12,000 km2) is rejected by the area CHECK instead.
	_, err = q.CreateSite(context.Background(), dbgen.CreateSiteParams{Name: "antimeridian-big", Geojson: string(fixtures["polygon-antimeridian"].Geometry)})
	require.Equal(t, sqlstateCheckViolation, pgCode(err))
}

func TestPolygonHoleAndSpatialPredicate(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	holed := loadSiteFixtures(t)["multipolygon-with-hole"]
	site := createSite(t, q, holed.Name, string(holed.Geometry))

	// A tiny polygon fully inside the hole (-93.195..-93.185 x 44.905..44.915) must not intersect.
	inHole := `{"type":"Polygon","coordinates":[[[-93.192,44.908],[-93.188,44.908],[-93.188,44.912],[-93.192,44.912],[-93.192,44.908]]]}`
	none, err := q.ListSitesIntersectingGeometry(context.Background(), dbgen.ListSitesIntersectingGeometryParams{Geojson: inHole, Limit: 10})
	require.NoError(t, err)
	require.Empty(t, none)
	require.NotNil(t, none, "an empty result is an empty slice, not nil")

	// A polygon on the solid ring between the hole and the exterior does intersect.
	onSolid := `{"type":"Polygon","coordinates":[[[-93.199,44.901],[-93.197,44.901],[-93.197,44.903],[-93.199,44.903],[-93.199,44.901]]]}`
	hit, err := q.ListSitesIntersectingGeometry(context.Background(), dbgen.ListSitesIntersectingGeometryParams{Geojson: onSolid, Limit: 10})
	require.NoError(t, err)
	require.Len(t, hit, 1)
	require.Equal(t, site.ID, hit[0].ID)

	// The second polygon of the MultiPolygon is found independently.
	second := `{"type":"Point","coordinates":[-93.165,44.905]}`
	pt, err := q.ListSitesIntersectingGeometry(context.Background(), dbgen.ListSitesIntersectingGeometryParams{Geojson: second, Limit: 10})
	require.NoError(t, err)
	require.Len(t, pt, 1)
}

func TestNoRowAndEmptyList(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)

	_, err := q.GetSite(context.Background(), uuid.New())
	require.ErrorIs(t, err, pgx.ErrNoRows)

	list, err := q.ListSites(context.Background(), 10)
	require.NoError(t, err)
	require.NotNil(t, list)
	require.Empty(t, list)
}

func TestKeysetPaginationIsStableAndComplete(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	poly := `{"type":"Polygon","coordinates":[[[-93.3,44.9],[-93.29,44.9],[-93.29,44.91],[-93.3,44.91],[-93.3,44.9]]]}`
	want := map[uuid.UUID]bool{}
	for i := 0; i < 5; i++ {
		want[createSite(t, q, "s", poly).ID] = true
	}

	ctx := context.Background()
	first, err := q.ListSites(ctx, 2)
	require.NoError(t, err)
	page := first
	seen := []uuid.UUID{}
	for len(page) > 0 {
		for _, s := range page {
			seen = append(seen, s.ID)
		}
		last := page[len(page)-1]
		next, err := q.ListSitesAfter(ctx, dbgen.ListSitesAfterParams{CreatedAt: last.CreatedAt, ID: last.ID, Limit: 2})
		require.NoError(t, err)
		page = page[:0]
		for _, r := range next {
			// sqlc emits one row type per query; identical field sets convert directly.
			page = append(page, dbgen.ListSitesRow(r))
		}
	}
	require.Len(t, seen, 5)
	got := map[uuid.UUID]bool{}
	for _, id := range seen {
		require.False(t, got[id], "no item appears on two pages")
		got[id] = true
	}
	require.Equal(t, want, got)
}

func TestTransactionRollbackLeavesNothingBehind(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	poly := `{"type":"Polygon","coordinates":[[[-93.3,44.9],[-93.29,44.9],[-93.29,44.91],[-93.3,44.91],[-93.3,44.9]]]}`

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	row := createSite(t, dbgen.New(tx), "rolled-back", poly)
	inTx, err := dbgen.New(tx).GetSite(ctx, row.ID)
	require.NoError(t, err, "visible inside the transaction")
	require.Equal(t, row.ID, inTx.ID)
	require.NoError(t, tx.Rollback(ctx))

	_, err = dbgen.New(pool).GetSite(ctx, row.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows, "rolled back on the same connection used by the generated queries")
}

func TestSceneRefNullableNumericJSONAndUpsert(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	ctx := context.Background()
	foot := `{"type":"Polygon","coordinates":[[[-93.31,44.94],[-93.29,44.94],[-93.29,44.96],[-93.31,44.96],[-93.31,44.94]]]}`

	var cover pgtype.Numeric
	require.NoError(t, cover.Scan("33.33"))
	first, err := q.UpsertSceneRef(ctx, dbgen.UpsertSceneRefParams{
		Provider: "synthetic", Collection: "demo", ItemID: "a", AcquiredAt: fixedTime(0),
		CloudCoverPercent: cover, Geojson: foot, Metadata: []byte(`{"n":1,"nested":{"b":[1,2]}}`),
	})
	require.NoError(t, err)
	require.True(t, first.CloudCoverPercent.Valid)
	v, err := first.CloudCoverPercent.Value()
	require.NoError(t, err)
	require.Equal(t, "33.33", v, "numeric(5,2) keeps exact decimal precision, no float error")
	require.JSONEq(t, `{"n":1,"nested":{"b":[1,2]}}`, string(first.Metadata))

	// Unknown cloud cover is NULL, never 0; the same identity is updated in place.
	again, err := q.UpsertSceneRef(ctx, dbgen.UpsertSceneRefParams{
		Provider: "synthetic", Collection: "demo", ItemID: "a", AcquiredAt: fixedTime(0),
		CloudCoverPercent: pgtype.Numeric{}, Geojson: foot, Metadata: []byte(`{}`),
	})
	require.NoError(t, err)
	require.Equal(t, first.ID, again.ID, "upsert keeps one row per (provider, collection, item)")
	require.False(t, again.CloudCoverPercent.Valid, "NULL, not zero")

	_, err = q.UpsertSceneRef(ctx, dbgen.UpsertSceneRefParams{
		Provider: "synthetic", Collection: "demo", ItemID: "b", AcquiredAt: fixedTime(1),
		Geojson: foot, Metadata: []byte(`[1,2]`),
	})
	require.Error(t, err)
	require.Equal(t, sqlstateCheckViolation, pgCode(err), "metadata must be a JSON object")

	var over pgtype.Numeric
	require.NoError(t, over.Scan("100.01"))
	_, err = q.UpsertSceneRef(ctx, dbgen.UpsertSceneRefParams{
		Provider: "synthetic", Collection: "demo", ItemID: "c", AcquiredAt: fixedTime(2),
		CloudCoverPercent: over, Geojson: foot, Metadata: []byte(`{}`),
	})
	require.Error(t, err)
}

type workflow struct {
	siteID        uuid.UUID
	before, after uuid.UUID
	comparison    dbgen.Comparison
	job           dbgen.CreateJobRow
}

func seedWorkflow(t *testing.T, pool dbgen.DBTX, key string) workflow {
	t.Helper()
	ctx := context.Background()
	q := dbgen.New(pool)
	foot := `{"type":"Polygon","coordinates":[[[-93.31,44.94],[-93.29,44.94],[-93.29,44.96],[-93.31,44.96],[-93.31,44.94]]]}`
	site := createSite(t, q, "wf-"+key, foot)
	mk := func(item string, sec int) uuid.UUID {
		r, err := q.UpsertSceneRef(ctx, dbgen.UpsertSceneRefParams{
			Provider: "synthetic", Collection: "demo", ItemID: item, AcquiredAt: fixedTime(sec),
			Geojson: foot, Metadata: []byte(`{}`),
		})
		require.NoError(t, err)
		return r.ID
	}
	w := workflow{siteID: site.ID, before: mk("before-"+key, 1), after: mk("after-"+key, 2)}
	hash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var err error
	w.comparison, err = q.CreateComparison(ctx, dbgen.CreateComparisonParams{
		SiteID: w.siteID, BeforeSceneID: w.before, AfterSceneID: w.after, IdempotencyKey: key,
		RequestHash: hash, DataMode: "synthetic_demo",
		RenderParameters: []byte(`{"width":128,"height":128,"bandCombination":"true_color"}`),
		Provenance:       []byte(`{"renderedAt":null}`),
	})
	require.NoError(t, err)
	w.job, err = q.CreateJob(ctx, dbgen.CreateJobParams{ComparisonID: w.comparison.ID, MaxAttempts: 3, RunAfter: time.Now().UTC()})
	require.NoError(t, err)
	return w
}

func TestComparisonAndJobAreAtomicAndIdempotent(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()

	// Comparison and job commit together...
	w := seedWorkflow(t, pool, "key-aaaaaaaa")
	found, err := dbgen.New(pool).GetComparisonByIdempotencyKey(ctx, "key-aaaaaaaa")
	require.NoError(t, err)
	require.Equal(t, w.comparison.ID, found.ComparisonID)
	require.Equal(t, w.job.ID, found.JobID)
	require.Equal(t, "queued", found.State)

	// ...a duplicate key inserts nothing and returns no row (ON CONFLICT DO NOTHING); the service
	// then re-reads by key and compares request_hash...
	_, err = dbgen.New(pool).CreateComparison(ctx, dbgen.CreateComparisonParams{
		SiteID: w.siteID, BeforeSceneID: w.before, AfterSceneID: w.after, IdempotencyKey: "key-aaaaaaaa",
		RequestHash: w.comparison.RequestHash, DataMode: "synthetic_demo",
		RenderParameters: []byte(`{}`), Provenance: []byte(`{}`),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	var comparisonCount, jobCount int
	require.NoError(t, pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM comparisons), (SELECT count(*) FROM jobs)").Scan(&comparisonCount, &jobCount))
	require.Equal(t, 1, comparisonCount)
	require.Equal(t, 1, jobCount)

	// ...and a failed transaction leaves neither a comparison nor a job.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	tq := dbgen.New(tx)
	_, err = tq.CreateComparison(ctx, dbgen.CreateComparisonParams{
		SiteID: w.siteID, BeforeSceneID: w.before, AfterSceneID: w.after, IdempotencyKey: "key-bbbbbbbb",
		RequestHash: w.comparison.RequestHash, DataMode: "synthetic_demo",
		RenderParameters: []byte(`{}`), Provenance: []byte(`{}`),
	})
	require.NoError(t, err)
	require.NoError(t, tx.Rollback(ctx))
	_, err = dbgen.New(pool).GetComparisonByIdempotencyKey(ctx, "key-bbbbbbbb")
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// Identical before/after scenes violate comparisons_distinct_scenes.
	_, err = dbgen.New(pool).CreateComparison(ctx, dbgen.CreateComparisonParams{
		SiteID: w.siteID, BeforeSceneID: w.before, AfterSceneID: w.before, IdempotencyKey: "key-cccccccc",
		RequestHash: w.comparison.RequestHash, DataMode: "synthetic_demo",
		RenderParameters: []byte(`{}`), Provenance: []byte(`{}`),
	})
	require.Equal(t, sqlstateCheckViolation, pgCode(err))

	recent, err := dbgen.New(pool).ListRecentComparisonsForSite(ctx, dbgen.ListRecentComparisonsForSiteParams{SiteID: w.siteID, Limit: 10})
	require.NoError(t, err)
	require.Len(t, recent, 1)
	require.True(t, recent[0].BeforeAcquiredAt.Before(recent[0].AfterAcquiredAt))
}

func TestJobLeaseClaimRetryAndStaleCompletion(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	w := seedWorkflow(t, pool, "key-jobsjobs")
	owner1, owner2 := "worker-1", "worker-2"
	now := time.Now().UTC().Truncate(time.Second)
	claimAt := now.Add(time.Minute) // after the job's run_after
	lease := claimAt.Add(30 * time.Second)

	// Nothing is claimable before run_after.
	_, err := q.ClaimNextJob(ctx, dbgen.ClaimNextJobParams{UpdatedAt: now.Add(-time.Hour), LeaseOwner: &owner1, LeaseExpiresAt: &lease})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	claimed, err := q.ClaimNextJob(ctx, dbgen.ClaimNextJobParams{UpdatedAt: claimAt, LeaseOwner: &owner1, LeaseExpiresAt: &lease})
	require.NoError(t, err)
	require.Equal(t, w.job.ID, claimed.ID)
	require.Equal(t, "running", claimed.State)
	require.EqualValues(t, 1, claimed.Attempts)

	// A second worker cannot claim a job whose lease is still valid.
	_, err = q.ClaimNextJob(ctx, dbgen.ClaimNextJobParams{UpdatedAt: claimAt.Add(10 * time.Second), LeaseOwner: &owner2, LeaseExpiresAt: &lease})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// After the lease expires it is reclaimed by another worker (at-least-once delivery).
	later := lease.Add(time.Minute)
	lease2 := later.Add(30 * time.Second)
	reclaimed, err := q.ClaimNextJob(ctx, dbgen.ClaimNextJobParams{UpdatedAt: later, LeaseOwner: &owner2, LeaseExpiresAt: &lease2})
	require.NoError(t, err)
	require.EqualValues(t, 2, reclaimed.Attempts)
	require.NotNil(t, claimed.LeaseToken)
	require.NotNil(t, reclaimed.LeaseToken)
	require.NotEqual(t, *claimed.LeaseToken, *reclaimed.LeaseToken, "every claim gets a fresh fencing token")

	// The original holder's late completion is rejected: 0 rows, the claim was lost.
	n, err := q.CompleteJobSucceeded(ctx, dbgen.CompleteJobSucceededParams{UpdatedAt: later, ID: w.job.ID, LeaseToken: claimed.LeaseToken})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)

	// Even the current holder cannot complete before the result is published...
	n, err = q.CompleteJobSucceeded(ctx, dbgen.CompleteJobSucceededParams{UpdatedAt: later, ID: w.job.ID, LeaseToken: reclaimed.LeaseToken})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)

	// ...and can once the provenance and both artifacts are published.
	publishResult(t, q, w.comparison.ID, *reclaimed.LeaseToken, later)
	n, err = q.CompleteJobSucceeded(ctx, dbgen.CompleteJobSucceededParams{UpdatedAt: later, ID: w.job.ID, LeaseToken: reclaimed.LeaseToken})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	job, err := q.GetJob(ctx, w.job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", job.State)
	require.NotNil(t, job.FinishedAt)
	require.Nil(t, job.FailureCode)
}

func TestJobFailureAndExhaustedLease(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	w := seedWorkflow(t, pool, "key-failfail")
	owner := "worker-1"
	now := time.Now().UTC().Truncate(time.Second)

	for attempt := 1; attempt <= 3; attempt++ {
		at := now.Add(time.Duration(attempt) * time.Hour)
		lease := at.Add(time.Second)
		c, err := q.ClaimNextJob(ctx, dbgen.ClaimNextJobParams{UpdatedAt: at, LeaseOwner: &owner, LeaseExpiresAt: &lease})
		require.NoError(t, err, "attempt %d", attempt)
		require.EqualValues(t, attempt, c.Attempts)
		if attempt < 3 {
			// Release for retry; the schedule is the retry time.
			n, err := q.ScheduleJobRetry(ctx, dbgen.ScheduleJobRetryParams{UpdatedAt: at, ID: w.job.ID, RunAfter: at.Add(time.Minute), LeaseToken: c.LeaseToken})
			require.NoError(t, err)
			require.EqualValues(t, 1, n)
		}
	}
	// Attempt 3 is the last: its lease expires and the job can never be claimed again.
	after := now.Add(10 * time.Hour)
	_, err := q.ClaimNextJob(ctx, dbgen.ClaimNextJobParams{UpdatedAt: after, LeaseOwner: &owner, LeaseExpiresAt: &after})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	failed, err := q.FailExpiredExhaustedJobs(ctx, after)
	require.NoError(t, err)
	require.EqualValues(t, 1, failed)
	job, err := q.GetJob(ctx, w.job.ID)
	require.NoError(t, err)
	require.Equal(t, "failed", job.State)
	require.NotNil(t, job.FailureCode)
	require.Equal(t, "internal_error", *job.FailureCode)

	// A failed job must carry all three failure fields; the CHECK enforces the state/failure pairing.
	_, err = pool.Exec(ctx, "UPDATE jobs SET failure_code = NULL WHERE id = $1", w.job.ID)
	require.Equal(t, sqlstateCheckViolation, pgCode(err))
}

func TestArtifactUpsertIsFencedRetrySafeConstrainedAndPublishedOnSuccess(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	w := seedWorkflow(t, pool, "key-artifact")
	owner := "worker-1"
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	lease := now.Add(30 * time.Second)
	claimed, err := q.ClaimNextJob(ctx, dbgen.ClaimNextJobParams{UpdatedAt: now, LeaseOwner: &owner, LeaseExpiresAt: &lease})
	require.NoError(t, err)
	token := *claimed.LeaseToken

	p := dbgen.UpsertArtifactParams{
		ComparisonID: w.comparison.ID, Role: "before", StorageKey: "a/before.png",
		Sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", MediaType: "image/png",
		ByteSize: 100, Width: 128, Height: 128,
		BoundWest: -93.305, BoundSouth: 44.947, BoundEast: -93.295, BoundNorth: 44.953, AcquiredAt: fixedTime(1),
		LeaseToken: token, Now: now,
	}
	a, err := q.UpsertArtifact(ctx, p)
	require.NoError(t, err)
	require.Equal(t, "EPSG:4326", a.Crs)
	p.ByteSize = 200 // a retried job renders again
	b, err := q.UpsertArtifact(ctx, p)
	require.NoError(t, err)
	require.Equal(t, a.ID, b.ID, "same (comparison, role) updates in place")
	require.EqualValues(t, 200, b.ByteSize)

	bad := p
	bad.Role = "after"
	bad.StorageKey = "a/after.png"
	bad.BoundWest, bad.BoundEast = -93.295, -93.305 // west >= east
	_, err = q.UpsertArtifact(ctx, bad)
	require.Equal(t, sqlstateCheckViolation, pgCode(err))

	// Fenced: another token or an expired lease writes nothing and gets no row.
	stale := p
	stale.LeaseToken = uuid.New()
	_, err = q.UpsertArtifact(ctx, stale)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	expired := p
	expired.Now = now.Add(31 * time.Second)
	_, err = q.UpsertArtifact(ctx, expired)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// Not visible until the job has succeeded; immutable afterwards.
	list, err := q.ListArtifactsForComparison(ctx, w.comparison.ID)
	require.NoError(t, err)
	require.Empty(t, list)
	_, err = q.GetArtifact(ctx, a.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	publishResult(t, q, w.comparison.ID, token, now)
	n, err := q.CompleteJobSucceeded(ctx, dbgen.CompleteJobSucceededParams{UpdatedAt: now, ID: w.job.ID, LeaseToken: &token})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	list, err = q.ListArtifactsForComparison(ctx, w.comparison.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, "before", list[0].Role)
	_, err = q.GetArtifact(ctx, a.ID)
	require.NoError(t, err)
	late := p
	late.ByteSize = 999
	_, err = q.UpsertArtifact(ctx, late)
	require.ErrorIs(t, err, pgx.ErrNoRows, "a published result cannot be overwritten, even with the old token")
}

func TestReviewsAreAppendOnlyAndOrdered(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	w := seedWorkflow(t, pool, "key-reviews")
	note := "south-west corner"

	r1, err := q.CreateReview(ctx, dbgen.CreateReviewParams{ComparisonID: w.comparison.ID, Decision: "change_observed", Note: &note, ActorLabel: "local-demo-user"})
	require.NoError(t, err)
	r2, err := q.CreateReview(ctx, dbgen.CreateReviewParams{ComparisonID: w.comparison.ID, Decision: "uncertain", ActorLabel: "local-demo-user"})
	require.NoError(t, err)
	require.Nil(t, r2.Note, "no note is NULL")
	require.Greater(t, r2.Seq, r1.Seq)

	list, err := q.ListReviewsForComparison(ctx, dbgen.ListReviewsForComparisonParams{ComparisonID: w.comparison.ID, Limit: 100})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{r2.ID, r1.ID}, []uuid.UUID{list[0].ID, list[1].ID}, "newest first")

	_, err = pool.Exec(ctx, "UPDATE reviews SET note = 'edited' WHERE id = $1", r1.ID)
	require.Equal(t, sqlstateObjectNotInState, pgCode(err))
	_, err = pool.Exec(ctx, "DELETE FROM reviews WHERE id = $1", r1.ID)
	require.Equal(t, sqlstateObjectNotInState, pgCode(err))

	_, err = q.CreateReview(ctx, dbgen.CreateReviewParams{ComparisonID: w.comparison.ID, Decision: "approved", ActorLabel: "x"})
	require.Equal(t, sqlstateCheckViolation, pgCode(err))
}

func TestSchemaVersionForReadiness(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	v, err := dbgen.New(pool).GetSchemaVersion(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 3, v)

	pool1, _ := newDatabase(t, 1)
	v, err = dbgen.New(pool1).GetSchemaVersion(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 1, v)
}

func TestMigrationUpgradePreservesExistingRowsAndDownRecovers(t *testing.T) {
	ctx := context.Background()
	pool, dbURL := newDatabase(t, 1) // previous migration level
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO sites (name, geom) VALUES ('seeded-at-level-1',
		   ST_Multi(ST_GeomFromGeoJSON('{"type":"Polygon","coordinates":[[[-93.305,44.947],[-93.295,44.947],[-93.295,44.953],[-93.305,44.953],[-93.305,44.947]]]}')))
		 RETURNING id`).Scan(&id))

	cfg, err := pgx.ParseConfig(dbURL)
	require.NoError(t, err)
	p := newGoose(t, cfg)
	res, err := p.UpTo(ctx, 2)
	require.NoError(t, err)
	require.Len(t, res, 1)

	got, err := dbgen.New(pool).GetSite(ctx, id)
	require.NoError(t, err, "the level-1 row survives the upgrade")
	require.Equal(t, "seeded-at-level-1", got.Name)
	require.Nil(t, got.Description, "new nullable column is NULL for existing rows")
	require.Greater(t, got.AreaSquareMeters, 500_000.0, "generated column is backfilled for existing rows")

	// Controlled development recovery: Down keeps the data.
	_, err = p.DownTo(ctx, 1)
	require.NoError(t, err)
	var name string
	require.NoError(t, pool.QueryRow(ctx, "SELECT name FROM sites WHERE id = $1", id).Scan(&name))
	require.Equal(t, "seeded-at-level-1", name)
	_, err = p.Up(ctx)
	require.NoError(t, err, "re-applying after Down works")
}
