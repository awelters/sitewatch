package db_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
)

// Hardening tests for the database contract through the GENERATED Go queries. They mirror
// tests/db/test_python_db_hardening.py and cover lease fencing and expiry, fenced and all-or-nothing
// result publication, idempotency and job claiming under real concurrency (separate connections),
// paging through every review, the constraints added by migration 00003 and the geometry rules that
// live in the database.

const (
	footprintJSON = `{"type":"Polygon","coordinates":[[[-93.31,44.94],[-93.29,44.94],[-93.29,44.96],[-93.31,44.96],[-93.31,44.94]]]}`
	requestHash   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	rendered      = `{"renderedAt":"2026-11-25T12:30:00Z"}`
)

// startTime is one minute ahead of the database clock because a new job is claimable from run_after.
func startTime() time.Time {
	return time.Now().UTC().Truncate(time.Second).Add(time.Minute)
}

func square(west, south, sizeLon, sizeLat float64) string {
	east, north := west+sizeLon, south+sizeLat
	return fmt.Sprintf(`{"type":"Polygon","coordinates":[[[%v,%v],[%v,%v],[%v,%v],[%v,%v],[%v,%v]]]}`,
		west, south, east, south, east, north, west, north, west, south)
}

func claimJob(t *testing.T, q *dbgen.Queries, at time.Time, owner string, lease time.Duration) dbgen.ClaimNextJobRow {
	t.Helper()
	expires := at.Add(lease)
	row, err := q.ClaimNextJob(context.Background(), dbgen.ClaimNextJobParams{UpdatedAt: at, LeaseOwner: &owner, LeaseExpiresAt: &expires})
	require.NoError(t, err)
	require.NotNil(t, row.LeaseToken)
	return row
}

func artifactParams(comparison uuid.UUID, role string, token uuid.UUID, now time.Time) dbgen.UpsertArtifactParams {
	return dbgen.UpsertArtifactParams{
		ComparisonID: comparison, Role: role, StorageKey: fmt.Sprintf("%s/%s.png", comparison, role),
		Sha256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", MediaType: "image/png",
		ByteSize: 100, Width: 128, Height: 128,
		BoundWest: -93.305, BoundSouth: 44.947, BoundEast: -93.295, BoundNorth: 44.953, AcquiredAt: fixedTime(1),
		LeaseToken: token, Now: now,
	}
}

// publishResult is what a worker does inside one transaction before it completes the job.
func publishResult(t *testing.T, q *dbgen.Queries, comparison, token uuid.UUID, now time.Time) {
	t.Helper()
	ctx := context.Background()
	n, err := q.UpdateComparisonProvenance(ctx, dbgen.UpdateComparisonProvenanceParams{
		ComparisonID: comparison, Provenance: []byte(rendered), LeaseToken: token, Now: now,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	for _, role := range []string{"before", "after"} {
		_, err := q.UpsertArtifact(ctx, artifactParams(comparison, role, token, now))
		require.NoError(t, err)
	}
}

func upsertScene(t *testing.T, q *dbgen.Queries, item string, at time.Time, geojson string) dbgen.UpsertSceneRefRow {
	t.Helper()
	row, err := q.UpsertSceneRef(context.Background(), dbgen.UpsertSceneRefParams{
		Provider: "p", Collection: "c", ItemID: item, AcquiredAt: at, Geojson: geojson, Metadata: []byte(`{}`),
	})
	require.NoError(t, err)
	return row
}

// --- lease fencing -------------------------------------------------------------------------------

func TestAnExpiredLeaseCannotMutateTheJobBeforeItIsReclaimed(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	w := seedWorkflow(t, pool, "key-expired1")
	t0 := startTime()
	token := *claimJob(t, q, t0, "w1", 30*time.Second).LeaseToken
	expired := t0.Add(31 * time.Second) // nobody has reclaimed it yet
	until := expired.Add(30 * time.Second)

	n, err := q.ExtendJobLease(ctx, dbgen.ExtendJobLeaseParams{UpdatedAt: expired, ID: w.job.ID, LeaseExpiresAt: &until, LeaseToken: &token})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)
	n, err = q.CompleteJobSucceeded(ctx, dbgen.CompleteJobSucceededParams{UpdatedAt: expired, ID: w.job.ID, LeaseToken: &token})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)
	n, err = q.ScheduleJobRetry(ctx, dbgen.ScheduleJobRetryParams{UpdatedAt: expired, ID: w.job.ID, RunAfter: expired, LeaseToken: &token})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)
	code, msg, retryable := "internal_error", "x", true
	n, err = q.FailJob(ctx, dbgen.FailJobParams{UpdatedAt: expired, ID: w.job.ID, FailureCode: &code, FailureMessage: &msg, FailureRetryable: &retryable, LeaseToken: &token})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)
	n, err = q.UpdateComparisonProvenance(ctx, dbgen.UpdateComparisonProvenanceParams{ComparisonID: w.comparison.ID, Provenance: []byte(rendered), LeaseToken: token, Now: expired})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)

	// While the lease is valid the same call succeeds (the control).
	valid := t0.Add(10 * time.Second)
	until = t0.Add(40 * time.Second)
	n, err = q.ExtendJobLease(ctx, dbgen.ExtendJobLeaseParams{UpdatedAt: valid, ID: w.job.ID, LeaseExpiresAt: &until, LeaseToken: &token})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
}

func TestAReusedOwnerLabelDoesNotReviveAStaleClaim(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	w := seedWorkflow(t, pool, "key-ownerreuse")
	t0 := startTime()
	first := claimJob(t, q, t0, "worker-1", 30*time.Second)
	t1 := t0.Add(5 * time.Minute)
	second := claimJob(t, q, t1, "worker-1", 30*time.Second) // same label, new claim
	require.EqualValues(t, 2, second.Attempts)
	require.NotEqual(t, *first.LeaseToken, *second.LeaseToken)
	old, current := *first.LeaseToken, *second.LeaseToken

	_, err := q.UpsertArtifact(ctx, artifactParams(w.comparison.ID, "before", old, t1))
	require.ErrorIs(t, err, pgx.ErrNoRows)
	n, err := q.CompleteJobSucceeded(ctx, dbgen.CompleteJobSucceededParams{UpdatedAt: t1, ID: w.job.ID, LeaseToken: &old})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)

	publishResult(t, q, w.comparison.ID, current, t1)
	n, err = q.CompleteJobSucceeded(ctx, dbgen.CompleteJobSucceededParams{UpdatedAt: t1, ID: w.job.ID, LeaseToken: &current})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)

	// A stale worker can no longer overwrite the published result.
	n, err = q.UpdateComparisonProvenance(ctx, dbgen.UpdateComparisonProvenanceParams{
		ComparisonID: w.comparison.ID, Provenance: []byte(`{"renderedAt":"2030-01-01T00:00:00Z"}`), LeaseToken: old, Now: t1,
	})
	require.NoError(t, err)
	require.EqualValues(t, 0, n)
}

func TestSuccessRequiresBothArtifactsAndARenderTime(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	w := seedWorkflow(t, pool, "key-needboth")
	t0 := startTime()
	token := *claimJob(t, q, t0, "w1", 30*time.Second).LeaseToken
	done := dbgen.CompleteJobSucceededParams{UpdatedAt: t0, ID: w.job.ID, LeaseToken: &token}

	n, err := q.CompleteJobSucceeded(ctx, done)
	require.NoError(t, err)
	require.EqualValues(t, 0, n, "nothing published yet")

	n, err = q.UpdateComparisonProvenance(ctx, dbgen.UpdateComparisonProvenanceParams{ComparisonID: w.comparison.ID, Provenance: []byte(rendered), LeaseToken: token, Now: t0})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	n, err = q.CompleteJobSucceeded(ctx, done)
	require.NoError(t, err)
	require.EqualValues(t, 0, n, "provenance but no artifacts")

	publishResult(t, q, w.comparison.ID, token, t0)
	n, err = q.CompleteJobSucceeded(ctx, done)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
}

// --- reviews -------------------------------------------------------------------------------------

func TestEveryReviewIsReachableByPagingNewestFirst(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	w := seedWorkflow(t, pool, "key-manyreviews")
	var created []uuid.UUID
	for i := range 130 {
		note := fmt.Sprintf("n%d", i)
		r, err := q.CreateReview(ctx, dbgen.CreateReviewParams{ComparisonID: w.comparison.ID, Decision: "uncertain", Note: &note, ActorLabel: "x"})
		require.NoError(t, err)
		created = append(created, r.ID)
	}
	count, err := q.CountReviewsForComparison(ctx, w.comparison.ID)
	require.NoError(t, err)
	require.EqualValues(t, 130, count)

	var seen []uuid.UUID
	page, err := q.ListReviewsForComparison(ctx, dbgen.ListReviewsForComparisonParams{ComparisonID: w.comparison.ID, Limit: 50})
	require.NoError(t, err)
	for len(page) > 0 {
		for _, r := range page {
			seen = append(seen, r.ID)
		}
		page, err = q.ListReviewsForComparisonBefore(ctx, dbgen.ListReviewsForComparisonBeforeParams{ComparisonID: w.comparison.ID, Seq: page[len(page)-1].Seq, Limit: 50})
		require.NoError(t, err)
	}
	for i, j := 0, len(created)-1; i < j; i, j = i+1, j-1 { // reverse to newest first
		created[i], created[j] = created[j], created[i]
	}
	require.Equal(t, created, seen, "all 130 reviews, strictly newest first")
}

// --- idempotency and concurrency (separate connections) ------------------------------------------

type outcome struct {
	created    bool
	comparison uuid.UUID
}

// postComparison is one request as a service would run it.
func postComparison(ctx context.Context, pool *pgxpool.Pool, key string, site, before, after uuid.UUID) (outcome, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return outcome{}, err
	}
	q := dbgen.New(tx)
	row, err := q.CreateComparison(ctx, dbgen.CreateComparisonParams{
		SiteID: site, BeforeSceneID: before, AfterSceneID: after, IdempotencyKey: key, RequestHash: requestHash,
		DataMode: "synthetic_demo", RenderParameters: []byte(`{}`), Provenance: []byte(`{}`),
	})
	if errors.Is(err, pgx.ErrNoRows) { // the key exists: a replay inserts nothing
		if err := tx.Rollback(ctx); err != nil {
			return outcome{}, err
		}
		found, err := dbgen.New(pool).GetComparisonByIdempotencyKey(ctx, key)
		return outcome{comparison: found.ComparisonID}, err
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return outcome{}, err
	}
	if _, err := q.CreateJob(ctx, dbgen.CreateJobParams{ComparisonID: row.ID, MaxAttempts: 3, RunAfter: time.Now().UTC()}); err != nil {
		_ = tx.Rollback(ctx)
		return outcome{}, err
	}
	return outcome{created: true, comparison: row.ID}, tx.Commit(ctx)
}

func TestConcurrentDuplicateRequestsCreateExactlyOneComparisonAndJob(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	site := createSite(t, q, "dup", footprintJSON)
	before := upsertScene(t, q, "b", fixedTime(1), footprintJSON)
	after := upsertScene(t, q, "a", fixedTime(2), footprintJSON)

	const callers = 12
	results := make([]outcome, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = postComparison(ctx, pool, "key-concurrent", site.ID, before.ID, after.ID)
		}()
	}
	wg.Wait()

	createdCount := 0
	ids := map[uuid.UUID]bool{}
	for i := range callers {
		require.NoError(t, errs[i])
		if results[i].created {
			createdCount++
		}
		ids[results[i].comparison] = true
	}
	require.Equal(t, 1, createdCount, "exactly one request creates the work")
	require.Len(t, ids, 1, "every caller sees the same comparison")

	var comparisons, jobs int
	require.NoError(t, pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM comparisons), (SELECT count(*) FROM jobs)").Scan(&comparisons, &jobs))
	require.Equal(t, 1, comparisons)
	require.Equal(t, 1, jobs)
}

func TestConcurrentWorkersClaimEachJobExactlyOnce(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	expected := map[uuid.UUID]bool{}
	for i := range 15 {
		w := seedWorkflow(t, pool, fmt.Sprintf("key-claim-%04d", i))
		expected[w.job.ID] = true
	}
	t0 := startTime()
	lease := t0.Add(5 * time.Minute)

	const workers = 6
	claimed := make([][]uuid.UUID, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			owner := fmt.Sprintf("w%d", i)
			for {
				row, err := q.ClaimNextJob(context.Background(), dbgen.ClaimNextJobParams{UpdatedAt: t0, LeaseOwner: &owner, LeaseExpiresAt: &lease})
				if errors.Is(err, pgx.ErrNoRows) {
					return
				}
				if err != nil {
					errs[i] = err
					return
				}
				if row.Attempts != 1 {
					errs[i] = fmt.Errorf("job %s claimed with attempts %d", row.ID, row.Attempts)
					return
				}
				claimed[i] = append(claimed[i], row.ID)
			}
		}()
	}
	wg.Wait()

	seen := map[uuid.UUID]bool{}
	total := 0
	for i := range workers {
		require.NoError(t, errs[i])
		for _, id := range claimed[i] {
			require.False(t, seen[id], "job %s was claimed twice", id)
			seen[id] = true
			total++
		}
	}
	require.Equal(t, 15, total, "none lost")
	require.Equal(t, expected, seen)
}

func TestAFailureCreatingTheJobRollsBackTheComparison(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	site := createSite(t, q, "atomic", footprintJSON)
	before := upsertScene(t, q, "b", fixedTime(1), footprintJSON)
	after := upsertScene(t, q, "a", fixedTime(2), footprintJSON)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	tq := dbgen.New(tx)
	cmp, err := tq.CreateComparison(ctx, dbgen.CreateComparisonParams{
		SiteID: site.ID, BeforeSceneID: before.ID, AfterSceneID: after.ID, IdempotencyKey: "key-atomic-1",
		RequestHash: requestHash, DataMode: "synthetic_demo", RenderParameters: []byte(`{}`), Provenance: []byte(`{}`),
	})
	require.NoError(t, err)
	_, err = tq.CreateJob(ctx, dbgen.CreateJobParams{ComparisonID: cmp.ID, MaxAttempts: 0, RunAfter: time.Now().UTC()}) // out of range
	require.Equal(t, sqlstateCheckViolation, pgCode(err))
	require.NoError(t, tx.Rollback(ctx))

	var comparisons, jobs int
	require.NoError(t, pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM comparisons), (SELECT count(*) FROM jobs)").Scan(&comparisons, &jobs))
	require.Zero(t, comparisons)
	require.Zero(t, jobs)
}

// --- constraints ---------------------------------------------------------------------------------

func TestJobAndKeyConstraintsRejectInconsistentRows(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	w := seedWorkflow(t, pool, "key-constraints")

	cases := []struct{ name, statement string }{
		{"attempts above max_attempts", "UPDATE jobs SET attempts = 4 WHERE id = $1"},
		{"partial failure data when queued", "UPDATE jobs SET failure_code = 'internal_error' WHERE id = $1"},
		{"lease owner without a token", "UPDATE jobs SET state='running', lease_owner='w', lease_expires_at=now() WHERE id = $1"},
	}
	for _, c := range cases {
		_, err := pool.Exec(ctx, c.statement, w.job.ID)
		require.Equal(t, sqlstateCheckViolation, pgCode(err), c.name)
	}
	_, err := pool.Exec(ctx, "UPDATE comparisons SET idempotency_key = 'has space key' WHERE id = $1", w.comparison.ID)
	require.Equal(t, sqlstateCheckViolation, pgCode(err), "key outside the API's character set")
}

func TestSceneRefsKeepIdentityFactsButRefreshCloudAndMetadata(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	first := upsertScene(t, q, "i", fixedTime(1), footprintJSON)

	var cloud pgtype.Numeric
	require.NoError(t, cloud.Scan("12.50"))
	again, err := q.UpsertSceneRef(ctx, dbgen.UpsertSceneRefParams{
		Provider: "p", Collection: "c", ItemID: "i", AcquiredAt: fixedTime(1).Add(9 * 24 * time.Hour), CloudCoverPercent: cloud,
		Geojson: `{"type":"Polygon","coordinates":[[[10,10],[11,10],[11,11],[10,11],[10,10]]]}`, Metadata: []byte(`{"refreshed":true}`),
	})
	require.NoError(t, err)
	require.Equal(t, first.ID, again.ID)
	require.True(t, again.AcquiredAt.Equal(first.AcquiredAt), "acquired_at is not rewritten")
	require.JSONEq(t, first.FootprintGeojson, again.FootprintGeojson, "footprint is not rewritten")
	require.JSONEq(t, `{"refreshed":true}`, string(again.Metadata))
	require.True(t, again.CloudCoverPercent.Valid)
}

func TestSceneMustIntersectTheSiteToBeEligible(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)
	site := createSite(t, q, "elig", footprintJSON)
	near := upsertScene(t, q, "near", fixedTime(1), footprintJSON)
	far := upsertScene(t, q, "far", fixedTime(2), `{"type":"Polygon","coordinates":[[[10,10],[11,10],[11,11],[10,11],[10,10]]]}`)

	ok, err := q.SceneRefIntersectsSite(ctx, dbgen.SceneRefIntersectsSiteParams{SceneID: near.ID, SiteID: site.ID})
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = q.SceneRefIntersectsSite(ctx, dbgen.SceneRefIntersectsSiteParams{SceneID: far.ID, SiteID: site.ID})
	require.NoError(t, err)
	require.False(t, ok)
	ok, err = q.SceneRefIntersectsSite(ctx, dbgen.SceneRefIntersectsSiteParams{SceneID: uuid.New(), SiteID: site.ID})
	require.NoError(t, err)
	require.False(t, ok, "an unknown scene is not eligible")
}

// --- geometry rules that live in the database ----------------------------------------------------

func TestATinyValidPolygonSurvivesARoundTripAtFullPrecision(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	poly := square(-93.305123456789, 44.947123456789, 0.00002, 0.00002) // about 2 m on a side
	row := createSite(t, q, "tiny", poly)
	require.GreaterOrEqual(t, row.AreaSquareMeters, 1.0)
	require.Less(t, row.AreaSquareMeters, 10.0)

	var want struct {
		Coordinates [][][]float64 `json:"coordinates"`
	}
	var got struct {
		Coordinates [][][][]float64 `json:"coordinates"`
	}
	require.NoError(t, jsonUnmarshal(poly, &want))
	require.NoError(t, jsonUnmarshal(row.GeometryGeojson, &got))
	ring := got.Coordinates[0][0]
	require.Len(t, ring, 5)
	for i, pos := range ring {
		for j := range pos {
			// The default 9 decimals would be off by up to 5e-10, a quarter of this polygon.
			require.InDelta(t, want.Coordinates[0][i][j], pos[j], 1e-12)
		}
	}
}

func TestAreaLimitsAreEnforcedByTheDatabase(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	ctx := context.Background()
	q := dbgen.New(pool)

	_, err := q.CreateSite(ctx, dbgen.CreateSiteParams{Name: "sub-meter", Geojson: square(0, 0, 4e-6, 4e-6)})
	require.Equal(t, sqlstateCheckViolation, pgCode(err))
	ok := createSite(t, q, "9.8k", square(0, 0, 0.89, 0.89))
	require.Less(t, ok.AreaSquareMeters, 1e10)
	_, err = q.CreateSite(ctx, dbgen.CreateSiteParams{Name: "10.3k", Geojson: square(0, 0, 0.91, 0.91)})
	require.Equal(t, sqlstateCheckViolation, pgCode(err))
}

func TestValidEdgeCasesTheAPIMustAlsoAccept(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	createSite(t, q, "on-180", `{"type":"Polygon","coordinates":[[[179.99,10],[180,10],[180,10.01],[179.99,10.01],[179.99,10]]]}`)
	createSite(t, q, "pole", `{"type":"Polygon","coordinates":[[[0,89.9],[0.1,89.9],[0.1,90],[0,90],[0,89.9]]]}`)
	cw := createSite(t, q, "cw", `{"type":"Polygon","coordinates":[[[0,0],[0,0.01],[0.01,0.01],[0.01,0],[0,0]]]}`)

	var got struct {
		Coordinates [][][][]float64 `json:"coordinates"`
	}
	require.NoError(t, jsonUnmarshal(cw.GeometryGeojson, &got))
	require.Equal(t, [][]float64{{0, 0}, {0, 0.01}, {0.01, 0.01}}, got.Coordinates[0][0][:3], "winding and vertex order are preserved")
}

func TestSceneFootprintsHaveNoSiteAreaLimit(t *testing.T) {
	pool, _ := newDatabase(t, 0)
	q := dbgen.New(pool)
	upsertScene(t, q, "big", fixedTime(1), square(-120, 30, 5, 5)) // roughly 300,000 km2: a footprint is not an AOI
}

// --- migration 00003 -----------------------------------------------------------------------------

func TestMigration00003BackfillsReviewOrderAndLeaseTokensAndGoesDown(t *testing.T) {
	ctx := context.Background()
	pool, dbURL := newDatabase(t, 2)

	var siteID, comparisonID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		"INSERT INTO sites (name, geom) VALUES ('s', ST_Multi(ST_GeomFromGeoJSON($1))) RETURNING id", footprintJSON).Scan(&siteID))
	var scenes [2]uuid.UUID
	for i, item := range []string{"a", "b"} {
		require.NoError(t, pool.QueryRow(ctx,
			`INSERT INTO scene_refs (provider, collection, item_id, acquired_at, footprint)
			 VALUES ('p','c',$1, now(), ST_Multi(ST_GeomFromGeoJSON($2))) RETURNING id`, item, footprintJSON).Scan(&scenes[i]))
	}
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO comparisons (site_id, before_scene_id, after_scene_id, idempotency_key, request_hash,
		     data_mode, render_parameters, provenance)
		 VALUES ($1,$2,$3,'key-upgrade1',$4,'synthetic_demo','{}','{}') RETURNING id`,
		siteID, scenes[0], scenes[1], requestHash).Scan(&comparisonID))
	_, err := pool.Exec(ctx,
		`INSERT INTO jobs (comparison_id, state, attempts, lease_owner, lease_expires_at, started_at)
		 VALUES ($1,'running',1,'w1', now() + interval '1 hour', now())`, comparisonID)
	require.NoError(t, err)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Inserted out of time order: created_at, not insertion order, defines history at level 2.
	for _, r := range []struct {
		minutes int
		note    string
	}{{5, "third"}, {1, "first"}, {3, "second"}} {
		_, err := pool.Exec(ctx,
			`INSERT INTO reviews (comparison_id, decision, note, actor_label, created_at) VALUES ($1,'uncertain',$2,'x',$3)`,
			comparisonID, r.note, base.Add(time.Duration(r.minutes)*time.Minute))
		require.NoError(t, err)
	}

	cfg, err := pgx.ParseConfig(dbURL)
	require.NoError(t, err)
	p := newGoose(t, cfg)
	_, err = p.Up(ctx)
	require.NoError(t, err)

	rows, err := pool.Query(ctx, "SELECT note FROM reviews ORDER BY seq")
	require.NoError(t, err)
	var notes []string
	for rows.Next() {
		var n string
		require.NoError(t, rows.Scan(&n))
		notes = append(notes, n)
	}
	rows.Close()
	require.Equal(t, []string{"first", "second", "third"}, notes)

	var hasToken bool
	require.NoError(t, pool.QueryRow(ctx, "SELECT lease_token IS NOT NULL FROM jobs").Scan(&hasToken))
	require.True(t, hasToken)
	fourth, err := dbgen.New(pool).CreateReview(ctx, dbgen.CreateReviewParams{ComparisonID: comparisonID, Decision: "uncertain", ActorLabel: "x"})
	require.NoError(t, err)
	require.Greater(t, fourth.Seq, int64(3), "the sequence continues after the backfill")
	_, err = pool.Exec(ctx, "UPDATE reviews SET note = 'edited'")
	require.Equal(t, sqlstateObjectNotInState, pgCode(err), "the append-only trigger is active again")

	_, err = p.DownTo(ctx, 2)
	require.NoError(t, err)
	var count, seqColumns int
	require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM reviews").Scan(&count))
	require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM information_schema.columns WHERE table_name='reviews' AND column_name='seq'").Scan(&seqColumns))
	require.Equal(t, 4, count, "rows survive Down")
	require.Zero(t, seqColumns)
	_, err = p.Up(ctx)
	require.NoError(t, err)
}
