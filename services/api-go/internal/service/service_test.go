package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/service"
	"github.com/awelters/sitewatch/services/api-go/internal/testenv"
)

var bg = context.Background()

// requireValidation asserts a 400 validation_failed whose issues include the pointer.
func requireValidation(t *testing.T, err error, pointer string) {
	t.Helper()
	var appErr *domain.Error
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, 400, appErr.Status, appErr.Detail)
	require.Equal(t, domain.CodeValidationFailed, appErr.Code)
	var pointers []string
	for _, issue := range appErr.Issues {
		pointers = append(pointers, issue.Pointer)
	}
	require.Contains(t, pointers, pointer)
}

func requireStatus(t *testing.T, err error, status int, code domain.Code) *domain.Error {
	t.Helper()
	var appErr *domain.Error
	require.ErrorAs(t, err, &appErr, "%v", err)
	require.Equal(t, status, appErr.Status)
	require.Equal(t, code, appErr.Code)
	return appErr
}

func count(t *testing.T, e *testenv.Env, table string) int {
	t.Helper()
	var n int
	require.NoError(t, e.Pool.QueryRow(bg, "SELECT count(*) FROM "+table).Scan(&n))
	return n
}

func siteIn(e *testenv.Env, t *testing.T, name, geometry string) (apigen.Site, error) {
	t.Helper()
	return e.Service.CreateSite(bg, service.SiteInput{Name: name, Geometry: json.RawMessage(geometry)})
}

func TestCreateSiteReturnsAMultiPolygonWithAnArea(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "A site", testenv.Poly)
	assert.Equal(t, "A site", site.Name)
	assert.Nil(t, site.Description, "an omitted description is null")
	assert.Greater(t, site.AreaSquareMeters, 500_000.0)
	assert.Less(t, site.AreaSquareMeters, 600_000.0)
	assert.Equal(t, time.UTC, site.CreatedAt.Location())

	mp, err := site.Geometry.AsMultiPolygon()
	require.NoError(t, err)
	assert.Equal(t, apigen.MultiPolygonTypeMultiPolygon, mp.Type)
	assert.Equal(t, [][][][]float64{{{{-93.305, 44.947}, {-93.295, 44.947}, {-93.295, 44.953}, {-93.305, 44.953}, {-93.305, 44.947}}}}, mp.Coordinates)
}

func TestCreateSiteDescriptionIsNullOrAValue(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	empty, hello := "", "hello"
	for _, tc := range []struct {
		description *string
		want        *string
	}{{nil, nil}, {&empty, &empty}, {&hello, &hello}} {
		site, err := e.Service.CreateSite(bg, service.SiteInput{Name: "d", Description: tc.description, Geometry: json.RawMessage(testenv.Poly)})
		require.NoError(t, err)
		assert.Equal(t, tc.want, site.Description)
		got, err := e.Service.GetSite(bg, site.Id)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got.Description)
	}
}

func TestCreateSiteKeepsWindingVerticesAndPrecision(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	clockwise := `{"type":"Polygon","coordinates":[[[0,0],[0,0.01],[0.01,0.01],[0.01,0],[0,0]]]}`
	site := e.CreateSite(t, "cw", clockwise)
	mp, err := site.Geometry.AsMultiPolygon()
	require.NoError(t, err)
	assert.Equal(t, [][]float64{{0, 0}, {0, 0.01}, {0.01, 0.01}, {0.01, 0}, {0, 0}}, mp.Coordinates[0][0], "winding and vertex order are preserved")

	precise := `{"type":"Polygon","coordinates":[[[-93.305123456789,44.947123456789],[-93.305023456789,44.947123456789],[-93.305023456789,44.947223456789],[-93.305123456789,44.947223456789],[-93.305123456789,44.947123456789]]]}`
	site = e.CreateSite(t, "tiny", precise)
	mp, err = site.Geometry.AsMultiPolygon()
	require.NoError(t, err)
	assert.Equal(t, []float64{-93.305123456789, 44.947123456789}, mp.Coordinates[0][0][0])
	assert.Equal(t, []float64{-93.305023456789, 44.947223456789}, mp.Coordinates[0][0][2])

	boundaries := e.CreateSite(t, "edges", `{"type":"Polygon","coordinates":[[[179.99,10],[180,10],[180,10.01],[179.99,10.01],[179.99,10]]]}`)
	assert.Greater(t, boundaries.AreaSquareMeters, 0.0)
	pole := e.CreateSite(t, "pole", `{"type":"Polygon","coordinates":[[[0,89.9],[0.1,89.9],[0.1,90],[0,90],[0,89.9]]]}`)
	assert.Greater(t, pole.AreaSquareMeters, 0.0)
}

func TestCreateSiteMapsDatabaseGeometryChecksTo400(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	cases := map[string]string{
		"self-intersecting":      `{"type":"Polygon","coordinates":[[[-93.3,44.9],[-93.29,44.91],[-93.29,44.9],[-93.3,44.91],[-93.3,44.9]]]}`,
		"hole outside exterior":  `{"type":"Polygon","coordinates":[[[0,0],[0.01,0],[0.01,0.01],[0,0.01],[0,0]],[[1,1],[1.01,1],[1.01,1.01],[1,1.01],[1,1]]]}`,
		"area above 10,000 km2":  `{"type":"Polygon","coordinates":[[[0,0],[2,0],[2,2],[0,2],[0,0]]]}`,
		"just above 10,000 km2":  `{"type":"Polygon","coordinates":[[[0,0],[0.91,0],[0.91,0.91],[0,0.91],[0,0]]]}`,
		"below one square meter": `{"type":"Polygon","coordinates":[[[0,0],[4e-06,0],[4e-06,4e-06],[0,4e-06],[0,0]]]}`,
	}
	for _, geometry := range cases {
		_, err := siteIn(e, t, "x", geometry)
		requireValidation(t, err, "/geometry")
	}
	assert.Equal(t, 0, count(t, e, "sites"), "rejected sites leave nothing behind")

	just := e.CreateSite(t, "9k", `{"type":"Polygon","coordinates":[[[0,0],[0.89,0],[0.89,0.89],[0,0.89],[0,0]]]}`)
	assert.Less(t, just.AreaSquareMeters, 1e10)
	assert.Greater(t, just.AreaSquareMeters, 9e9)
}

func TestCreateSiteAppliesTheAPIRulesBeforeTheDatabase(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	for _, tc := range []struct{ geometry, pointer string }{
		{`{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1],[0,1],[0.5,0.5]]]}`, "/geometry/coordinates/0"},
		{`{"type":"Polygon","coordinates":[[[190,10],[191,10],[191,11],[190,10]]]}`, "/geometry/coordinates/0/0"},
		{`{"type":"Polygon","coordinates":[[[179.95,10],[-179.95,10],[-179.95,10.05],[179.95,10]]]}`, "/geometry/coordinates/0"},
		{`{"type":"Point","coordinates":[0,0]}`, "/geometry/type"},
	} {
		_, err := siteIn(e, t, "x", tc.geometry)
		requireValidation(t, err, tc.pointer)
	}
}

func TestListSitesPagesNewestFirstAndTheLimitMayChange(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	empty, err := e.Service.ListSites(bg, 25, nil)
	require.NoError(t, err)
	assert.NotNil(t, empty.Items)
	assert.Empty(t, empty.Items)
	assert.Nil(t, empty.NextCursor)

	var created []uuid.UUID
	for i := 0; i < 5; i++ {
		created = append([]uuid.UUID{e.CreateSite(t, fmt.Sprintf("s%d", i), testenv.Poly).Id}, created...)
	}
	var got []uuid.UUID
	var cursor *string
	for _, limit := range []int{2, 1, 5} { // the page size changes between pages
		page, err := e.Service.ListSites(bg, limit, cursor)
		require.NoError(t, err)
		for _, s := range page.Items {
			got = append(got, s.Id)
		}
		cursor = page.NextCursor
		if cursor == nil {
			break
		}
	}
	assert.Equal(t, created, got, "newest first, no gaps, no repeats")
	assert.Nil(t, cursor)

	_, err = e.Service.ListSites(bg, 2, ptr("garbage"))
	requireValidation(t, err, "cursor")

	// A cursor made for another query kind is refused.
	scenes, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: created[0], Start: time.Date(2022, 5, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2022, 10, 31, 0, 0, 0, 0, time.UTC), Limit: ptr(1)})
	require.NoError(t, err)
	require.NotNil(t, scenes.NextCursor)
	_, err = e.Service.ListSites(bg, 2, scenes.NextCursor)
	requireValidation(t, err, "cursor")
}

func ptr[T any](v T) *T { return &v }

func TestGetSiteNotFoundAndRecentComparisons(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	_, err := e.Service.GetSite(bg, uuid.New())
	_ = requireStatus(t, err, 404, domain.CodeNotFound)

	site := e.CreateSite(t, "detail", testenv.Poly)
	detail, err := e.Service.GetSite(bg, site.Id)
	require.NoError(t, err)
	assert.NotNil(t, detail.RecentComparisons)
	assert.Empty(t, detail.RecentComparisons)

	scenes := e.FullSearch(t, site.Id)
	for i := 1; i <= 12; i++ {
		e.Compare(t, site.Id, scenes[0].Id, scenes[1+i%5].Id, fmt.Sprintf("recent-key-%02d", i))
	}
	detail, err = e.Service.GetSite(bg, site.Id)
	require.NoError(t, err)
	require.Len(t, detail.RecentComparisons, 10, "at most ten summaries")
	for i := 1; i < len(detail.RecentComparisons); i++ {
		assert.False(t, detail.RecentComparisons[i-1].CreatedAt.Before(detail.RecentComparisons[i].CreatedAt), "newest first")
	}
	assert.Equal(t, scenes[0].AcquiredAt, detail.RecentComparisons[0].BeforeAcquiredAt)
	assert.Equal(t, apigen.SyntheticDemo, detail.RecentComparisons[0].DataMode)
}

// ---- scene search ----------------------------------------------------------------------------

var (
	fullStart = time.Date(2022, 5, 1, 0, 0, 0, 0, time.UTC)
	fullEnd   = time.Date(2022, 10, 31, 23, 59, 59, 0, time.UTC)
)

func itemIDs(scenes []apigen.Scene) []string {
	out := make([]string, len(scenes))
	for i, s := range scenes {
		out[i] = s.ItemId
	}
	return out
}

func TestSearchScenesFullIntervalOldestFirst(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "search", testenv.Poly)
	result, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
	require.NoError(t, err)
	assert.Equal(t, apigen.SyntheticDemo, result.DataMode)
	assert.Nil(t, result.NextCursor)
	assert.WithinDuration(t, time.Now(), result.SearchedAt, time.Minute)
	assert.Equal(t, time.UTC, result.SearchedAt.Location())
	assert.Equal(t, []string{"synthetic-scene-0001", "synthetic-scene-0002", "synthetic-scene-0003", "synthetic-scene-0004", "synthetic-scene-0005", "synthetic-scene-0006"}, itemIDs(result.Items))

	byItem := map[string]apigen.Scene{}
	for _, s := range result.Items {
		byItem[s.ItemId] = s
		assert.Equal(t, "synthetic", s.Provider)
		assert.Equal(t, "synthetic-demo", s.Collection)
		assert.Equal(t, apigen.MultiPolygonTypeMultiPolygon, s.Footprint.Type)
	}
	assert.Nil(t, byItem["synthetic-scene-0002"].CloudCoverPercent, "unknown cloud cover stays null")
	require.NotNil(t, byItem["synthetic-scene-0004"].CloudCoverPercent)
	assert.Equal(t, 0.0, *byItem["synthetic-scene-0004"].CloudCoverPercent, "a real zero stays zero")
	assert.Equal(t, 62.5, *byItem["synthetic-scene-0003"].CloudCoverPercent)

	// Searching again returns the same application ids (scene refs are remembered, not duplicated).
	again, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
	require.NoError(t, err)
	for i := range result.Items {
		assert.Equal(t, result.Items[i].Id, again.Items[i].Id)
	}
	assert.Equal(t, 6, count(t, e, "scene_refs"))
}

func TestSearchScenesFilters(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "filters", testenv.Poly)
	search := func(in service.SearchInput) []string {
		in.SiteID = site.Id
		out, err := e.Service.SearchScenes(bg, in)
		require.NoError(t, err)
		return itemIDs(out.Items)
	}
	assert.Equal(t, []string{"synthetic-scene-0001", "synthetic-scene-0002", "synthetic-scene-0004"},
		search(service.SearchInput{Start: fullStart, End: fullEnd, MaxCloudCover: ptr(10.0)}), "unknown cloud cover is kept")
	assert.Equal(t, []string{"synthetic-scene-0002", "synthetic-scene-0004"},
		search(service.SearchInput{Start: fullStart, End: fullEnd, MaxCloudCover: ptr(0.0)}))
	assert.Equal(t, []string{"synthetic-scene-0002", "synthetic-scene-0003", "synthetic-scene-0004"},
		search(service.SearchInput{Start: time.Date(2022, 6, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2022, 8, 31, 23, 59, 59, 0, time.UTC)}))
	offset := time.FixedZone("x", 2*3600)
	assert.Len(t, search(service.SearchInput{Start: time.Date(2022, 5, 1, 2, 0, 0, 0, offset), End: time.Date(2022, 10, 31, 18, 59, 59, 0, time.FixedZone("y", -5*3600))}), 6, "offsets are normalized")
	assert.Empty(t, search(service.SearchInput{Start: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2030, 2, 1, 0, 0, 0, 0, time.UTC)}))

	far := e.CreateSite(t, "far", testenv.FarPoly)
	before := count(t, e, "scene_refs")
	out, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: far.Id, Start: fullStart, End: fullEnd})
	require.NoError(t, err)
	assert.NotNil(t, out.Items)
	assert.Empty(t, out.Items, "scenes that do not intersect the site are never returned")
	assert.Equal(t, before, count(t, e, "scene_refs"), "...and are not remembered")
}

func TestSearchScenesPagingAndCursorBinding(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "paging", testenv.Poly)
	in := service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd, Limit: ptr(2)}
	var all []string
	for page := 0; page < 3; page++ {
		out, err := e.Service.SearchScenes(bg, in)
		require.NoError(t, err)
		require.Len(t, out.Items, 2)
		all = append(all, itemIDs(out.Items)...)
		if page < 2 {
			require.NotNil(t, out.NextCursor)
		} else {
			assert.Nil(t, out.NextCursor)
		}
		in.Cursor = out.NextCursor
		if page == 0 {
			in.Limit = ptr(2)
		}
	}
	assert.Equal(t, []string{"synthetic-scene-0001", "synthetic-scene-0002", "synthetic-scene-0003", "synthetic-scene-0004", "synthetic-scene-0005", "synthetic-scene-0006"}, all)

	first, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd, Limit: ptr(2)})
	require.NoError(t, err)
	// The cursor does not depend on the page size...
	bigger, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd, Limit: ptr(4), Cursor: first.NextCursor})
	require.NoError(t, err)
	assert.Equal(t, []string{"synthetic-scene-0003", "synthetic-scene-0004", "synthetic-scene-0005", "synthetic-scene-0006"}, itemIDs(bigger.Items))
	// ...but is bound to the interval, the cloud filter and the site.
	for _, other := range []service.SearchInput{
		{SiteID: site.Id, Start: fullStart, End: fullEnd, MaxCloudCover: ptr(50.0)},
		{SiteID: site.Id, Start: fullStart.Add(time.Hour), End: fullEnd},
		{SiteID: site.Id, Start: fullStart, End: fullEnd.Add(time.Hour)},
		{SiteID: e.CreateSite(t, "other", testenv.Poly).Id, Start: fullStart, End: fullEnd},
	} {
		other.Cursor = first.NextCursor
		_, err := e.Service.SearchScenes(bg, other)
		requireValidation(t, err, "/cursor")
	}
}

func TestSearchScenesValidatesBeforeCallingTheProvider(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "v", testenv.Poly)
	for _, in := range []service.SearchInput{
		{Start: fullEnd, End: fullStart},
		{Start: fullStart, End: fullStart},
		{Start: time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2023, 1, 3, 0, 0, 0, 0, time.UTC)},
	} {
		in.SiteID = site.Id
		_, err := e.Service.SearchScenes(bg, in)
		requireValidation(t, err, "/endTime")
	}
	exactly366 := service.SearchInput{SiteID: site.Id, Start: time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2023, 1, 2, 0, 0, 0, 0, time.UTC)}
	_, err := e.Service.SearchScenes(bg, exactly366)
	require.NoError(t, err, "366 days is allowed")

	_, err = e.Service.SearchScenes(bg, service.SearchInput{SiteID: uuid.New(), Start: fullStart, End: fullEnd})
	_ = requireStatus(t, err, 404, domain.CodeNotFound)
}

func TestSearchScenesMapsProviderOutcomes(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	for name, want := range map[string]struct {
		status     int
		code       domain.Code
		retryAfter int
	}{
		"fake-outcome:access-denied": {502, domain.CodeUpstreamDenied, 0},
		"fake-outcome:rate-limited":  {429, domain.CodeUpstreamRateLimited, 2},
		"fake-outcome:timeout":       {504, domain.CodeUpstreamTimeout, 0},
	} {
		site := e.CreateSite(t, name, testenv.Poly)
		_, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
		appErr := requireStatus(t, err, want.status, want.code)
		if want.retryAfter > 0 {
			require.NotNil(t, appErr.RetryAfter)
			assert.Equal(t, want.retryAfter, *appErr.RetryAfter)
		}
		assert.NotContains(t, appErr.Detail, "fake-outcome", "the safe message never echoes internals")
	}
	site := e.CreateSite(t, "fake-outcome:empty-results", testenv.Poly)
	out, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
	require.NoError(t, err)
	assert.NotNil(t, out.Items)
	assert.Empty(t, out.Items)
	assert.Equal(t, 0, count(t, e, "scene_refs"))
}

// stubProvider returns canned candidates and records contexts.
type stubProvider struct {
	mu         sync.Mutex
	candidates func() []planet.SceneCandidate
	err        error
	onSearch   func(ctx context.Context)
	descriptor planet.Descriptor
}

func (s *stubProvider) Descriptor() planet.Descriptor {
	if s.descriptor.Name != "" {
		return s.descriptor
	}
	return planet.Descriptor{Name: "synthetic", Collection: "synthetic-demo", DataMode: "synthetic_demo", RenderWidth: 128, RenderHeight: 128, License: "CC0-1.0", Attribution: "stub"}
}

func (s *stubProvider) Search(ctx context.Context, _ planet.SearchQuery) ([]planet.SceneCandidate, error) {
	if s.onSearch != nil {
		s.onSearch(ctx)
	}
	if s.err != nil {
		return nil, s.err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.candidates(), nil
}

func (s *stubProvider) Render(context.Context, planet.RenderRequest) (planet.RenderedImage, error) {
	return planet.RenderedImage{}, planet.NewError(planet.CodeNoImagery)
}

const squareAt = `{"type":"MultiPolygon","coordinates":[[[[-93.31,44.94],[-93.29,44.94],[-93.29,44.96],[-93.31,44.96],[-93.31,44.94]]]]}`

func candidate(id string, at time.Time, cloud *float64, footprint string) planet.SceneCandidate {
	return planet.SceneCandidate{ItemID: id, AcquiredAt: at, CloudCover: cloud, FootprintGeoJSON: footprint}
}

func TestSearchScenesRefreshesCloudCoverButNeverFactsAboutTheItem(t *testing.T) {
	at := time.Date(2022, 6, 1, 10, 0, 0, 0, time.UTC)
	calls := 0
	provider := &stubProvider{candidates: func() []planet.SceneCandidate {
		calls++
		if calls == 1 {
			return []planet.SceneCandidate{candidate("item-1", at, ptr(10.0), squareAt)}
		}
		// The provider now reports another time, footprint and cloud cover for the same item.
		moved := `{"type":"MultiPolygon","coordinates":[[[[10,10],[11,10],[11,11],[10,11],[10,10]]]]}`
		return []planet.SceneCandidate{candidate("item-1", at, ptr(33.25), moved)}
	}}
	e := testenv.New(t, testenv.Options{Provider: provider})
	site := e.CreateSite(t, "refresh", testenv.Poly)
	in := service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd}
	first, err := e.Service.SearchScenes(bg, in)
	require.NoError(t, err)
	require.Len(t, first.Items, 1)
	assert.Equal(t, 10.0, *first.Items[0].CloudCoverPercent)

	second, err := e.Service.SearchScenes(bg, in)
	require.NoError(t, err)
	require.Len(t, second.Items, 1, "the stored footprint still intersects the site")
	assert.Equal(t, first.Items[0].Id, second.Items[0].Id)
	assert.Equal(t, 33.25, *second.Items[0].CloudCoverPercent, "cloud cover is refreshable")
	assert.Equal(t, first.Items[0].Footprint, second.Items[0].Footprint, "a footprint is not rewritten by a later search")
}

func TestSearchScenesSkipsProviderFootprintsTheDatabaseRejects(t *testing.T) {
	at := time.Date(2022, 6, 1, 10, 0, 0, 0, time.UTC)
	bowtie := `{"type":"MultiPolygon","coordinates":[[[[-93.31,44.94],[-93.29,44.96],[-93.29,44.94],[-93.31,44.96],[-93.31,44.94]]]]}`
	provider := &stubProvider{candidates: func() []planet.SceneCandidate {
		return []planet.SceneCandidate{
			candidate("bad-geojson", at, nil, `{"type":"MultiPolygon","coordinates":"nope"}`),
			candidate("self-intersecting", at.Add(time.Hour), nil, bowtie),
			candidate("good", at.Add(2*time.Hour), nil, squareAt),
		}
	}}
	e := testenv.New(t, testenv.Options{Provider: provider})
	site := e.CreateSite(t, "skips", testenv.Poly)
	out, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
	require.NoError(t, err)
	assert.Equal(t, []string{"good"}, itemIDs(out.Items))
	assert.Equal(t, 1, count(t, e, "scene_refs"))
	assert.Contains(t, e.Logs.String(), "scene_footprint_rejected")
}

func TestSearchScenesSameInstantScenesAreOrderedByID(t *testing.T) {
	at := time.Date(2022, 6, 1, 10, 0, 0, 0, time.UTC)
	provider := &stubProvider{candidates: func() []planet.SceneCandidate {
		var out []planet.SceneCandidate
		for i := 0; i < 5; i++ {
			out = append(out, candidate(fmt.Sprintf("tie-%d", i), at, nil, squareAt))
		}
		return out
	}}
	e := testenv.New(t, testenv.Options{Provider: provider})
	site := e.CreateSite(t, "ties", testenv.Poly)
	var ids []uuid.UUID
	in := service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd, Limit: ptr(2)}
	for {
		out, err := e.Service.SearchScenes(bg, in)
		require.NoError(t, err)
		for _, s := range out.Items {
			ids = append(ids, s.Id)
		}
		if out.NextCursor == nil {
			break
		}
		in.Cursor = out.NextCursor
	}
	require.Len(t, ids, 5, "no scene is lost or repeated across pages even when acquired at the same instant")
	for i := 1; i < len(ids); i++ {
		assert.Less(t, ids[i-1].String(), ids[i].String(), "ties are ordered by id")
	}
}

func TestSearchScenesProviderProblems(t *testing.T) {
	e := testenv.New(t, testenv.Options{Provider: &stubProvider{err: planet.ErrTooManyScenes}})
	site := e.CreateSite(t, "many", testenv.Poly)
	_, err := e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
	requireValidation(t, err, "/endTime")

	unavailable := planet.NewError(planet.CodeUpstreamUnavailable)
	e = testenv.New(t, testenv.Options{Provider: &stubProvider{err: unavailable}})
	site = e.CreateSite(t, "down", testenv.Poly)
	_, err = e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
	appErr := requireStatus(t, err, 503, domain.CodeUpstreamUnavailable)
	require.NotNil(t, appErr.RetryAfter)

	e = testenv.New(t, testenv.Options{Provider: &stubProvider{err: errors.New("unexpected: secret=hunter2")}})
	site = e.CreateSite(t, "odd", testenv.Poly)
	_, err = e.Service.SearchScenes(bg, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
	require.Error(t, err)
	classified := service.Classify(err)
	assert.Equal(t, 500, classified.Status)
	assert.NotContains(t, classified.Detail, "hunter2")
}

func TestSearchScenesCancellationLeavesNothingBehind(t *testing.T) {
	entered := make(chan struct{})
	provider := &stubProvider{
		candidates: func() []planet.SceneCandidate { return nil },
		onSearch: func(ctx context.Context) {
			close(entered)
			<-ctx.Done()
		},
		err: context.Canceled,
	}
	e := testenv.New(t, testenv.Options{Provider: provider})
	site := e.CreateSite(t, "cancel", testenv.Poly)
	ctx, cancel := context.WithCancel(bg)
	errCh := make(chan error, 1)
	go func() {
		_, err := e.Service.SearchScenes(ctx, service.SearchInput{SiteID: site.Id, Start: fullStart, End: fullEnd})
		errCh <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 503, service.Classify(err).Status)
	case <-time.After(5 * time.Second):
		t.Fatal("the search did not stop after cancellation")
	}

	// A canceled database call also returns promptly and leaves no transaction open.
	ctx2, cancel2 := context.WithCancel(bg)
	cancel2()
	_, err := e.Service.ListSites(ctx2, 10, nil)
	require.Error(t, err)
	var idle int
	require.NoError(t, e.Pool.QueryRow(bg, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state = 'idle in transaction'").Scan(&idle))
	assert.Equal(t, 0, idle)
}

// ---- comparisons -----------------------------------------------------------------------------

func TestCreateComparisonIdempotencyProtocol(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "cmp", testenv.Poly)
	scenes := e.FullSearch(t, site.Id)
	key := "idem-key-" + uuid.NewString()

	first := e.Compare(t, site.Id, scenes[0].Id, scenes[4].Id, key)
	assert.Equal(t, apigen.Queued, first.State)
	assert.Equal(t, "/jobs/"+first.JobId.String(), first.JobUrl)
	assert.Equal(t, 1, count(t, e, "comparisons"))
	assert.Equal(t, 1, count(t, e, "jobs"))

	replay := e.Compare(t, site.Id, scenes[0].Id, scenes[4].Id, key)
	assert.Equal(t, first, replay, "same key and request: the same work")
	assert.Equal(t, 1, count(t, e, "comparisons"))

	_, err := e.Service.CreateComparison(bg, service.ComparisonInput{Key: key, SiteID: site.Id, BeforeID: scenes[0].Id, AfterID: scenes[3].Id})
	_ = requireStatus(t, err, 409, domain.CodeIdempotencyConflict)

	other := e.Compare(t, site.Id, scenes[0].Id, scenes[4].Id, key+"-2")
	assert.NotEqual(t, first.ComparisonId, other.ComparisonId)

	// The replay reports the job's CURRENT state, not a stored copy of the first answer.
	require.EqualValues(t, "succeeded", e.RunNext(t))
	replay = e.Compare(t, site.Id, scenes[0].Id, scenes[4].Id, key)
	assert.Equal(t, first.JobId, replay.JobId)
	assert.Equal(t, apigen.Succeeded, replay.State)
}

func TestCreateComparisonValidationOrderAndKeyNotConsumed(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "order", testenv.Poly)
	far := e.CreateSite(t, "far", testenv.FarPoly)
	scenes := e.FullSearch(t, site.Id)
	create := func(key string, siteID, before, after uuid.UUID) error {
		_, err := e.Service.CreateComparison(bg, service.ComparisonInput{Key: key, SiteID: siteID, BeforeID: before, AfterID: after})
		return err
	}
	key := "order-key-" + uuid.NewString()

	// 404s come first, in this order: site, before scene, after scene.
	err := create(key, uuid.New(), uuid.New(), uuid.New())
	assert.Contains(t, requireStatus(t, err, 404, domain.CodeNotFound).Detail, "site")
	err = create(key, site.Id, uuid.New(), uuid.New())
	assert.Contains(t, requireStatus(t, err, 404, domain.CodeNotFound).Detail, "beforeSceneId")
	err = create(key, site.Id, scenes[0].Id, uuid.New())
	assert.Contains(t, requireStatus(t, err, 404, domain.CodeNotFound).Detail, "afterSceneId")

	requireValidation(t, create(key, site.Id, scenes[1].Id, scenes[1].Id), "/afterSceneId")
	requireValidation(t, create(key, site.Id, scenes[3].Id, scenes[1].Id), "/beforeSceneId")
	err = create(key, far.Id, scenes[0].Id, scenes[1].Id)
	requireValidation(t, err, "/beforeSceneId")
	requireValidation(t, err, "/afterSceneId")

	assert.Equal(t, 0, count(t, e, "comparisons"), "rejected requests write nothing")
	require.NoError(t, create(key, site.Id, scenes[0].Id, scenes[1].Id), "a rejected request does not consume its key")
}

func TestCreateComparisonRefusesScenesOfAnotherDataSource(t *testing.T) {
	// A scene remembered while another provider was active cannot be rendered by this server.
	other := &stubProvider{
		descriptor: planet.Descriptor{Name: "planet", Collection: "byoc-x", DataMode: "planet_sandbox", RenderWidth: 8, RenderHeight: 8},
		candidates: func() []planet.SceneCandidate {
			return []planet.SceneCandidate{candidate("live-1", time.Date(2022, 6, 1, 0, 0, 0, 0, time.UTC), nil, squareAt)}
		},
	}
	e := testenv.New(t, testenv.Options{Provider: other})
	site := e.CreateSite(t, "mismatch", testenv.Poly)
	scenes := e.FullSearch(t, site.Id)
	require.Len(t, scenes, 1)
	other.descriptor = planet.Descriptor{} // the server now runs the synthetic provider
	err := func() error {
		_, err := e.Service.CreateComparison(bg, service.ComparisonInput{Key: "mismatch-key-1", SiteID: site.Id, BeforeID: scenes[0].Id, AfterID: scenes[0].Id})
		return err
	}()
	requireValidation(t, err, "/afterSceneId")
}

func TestConcurrentDuplicateRequestsCreateExactlyOneJob(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "race", testenv.Poly)
	scenes := e.FullSearch(t, site.Id)
	const n = 24
	results := make([]apigen.JobAccepted, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = e.Service.CreateComparison(bg, service.ComparisonInput{
				Key: "race-key-0001", SiteID: site.Id, BeforeID: scenes[0].Id, AfterID: scenes[5].Id,
			})
		}()
	}
	close(start)
	wg.Wait()
	for i := range results {
		require.NoError(t, errs[i])
		assert.Equal(t, results[0].JobId, results[i].JobId)
		assert.Equal(t, results[0].ComparisonId, results[i].ComparisonId)
	}
	assert.Equal(t, 1, count(t, e, "comparisons"))
	assert.Equal(t, 1, count(t, e, "jobs"))
}

func TestConcurrentConflictingRequestsOneWinsTheRestConflict(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	site := e.CreateSite(t, "race2", testenv.Poly)
	scenes := e.FullSearch(t, site.Id)
	const n = 12
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = e.Service.CreateComparison(bg, service.ComparisonInput{
				Key: "race-key-0002", SiteID: site.Id, BeforeID: scenes[0].Id, AfterID: scenes[1+i%4].Id,
			})
		}()
	}
	close(start)
	wg.Wait()
	wins, conflicts := 0, 0
	for _, err := range errs {
		if err == nil {
			wins++
			continue
		}
		_ = requireStatus(t, err, 409, domain.CodeIdempotencyConflict)
		conflicts++
	}
	assert.GreaterOrEqual(t, wins, 1)
	assert.Equal(t, n, wins+conflicts)
	assert.Equal(t, 1, count(t, e, "comparisons"), "exactly one comparison per key")
	assert.Equal(t, 1, count(t, e, "jobs"))
}

func TestJobAndComparisonViewsBeforeAndAfterTheJob(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	queued := e.Queued(t, "views")

	job := e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Queued, job.State)
	assert.Equal(t, 0, job.Attempts)
	assert.Equal(t, 3, job.MaxAttempts)
	assert.Nil(t, job.StartedAt)
	assert.Nil(t, job.FinishedAt)
	assert.Nil(t, job.Failure)
	assert.Nil(t, job.ComparisonUrl)
	require.NotNil(t, job.NextAttemptAt)

	cmp, err := e.Service.GetComparison(bg, queued.ComparisonId)
	require.NoError(t, err)
	assert.NotNil(t, cmp.Artifacts)
	assert.Empty(t, cmp.Artifacts)
	assert.NotNil(t, cmp.Reviews)
	assert.Empty(t, cmp.Reviews)
	assert.Equal(t, 0, cmp.ReviewCount)
	assert.Nil(t, cmp.Provenance.RenderedAt, "no render time until the job has succeeded")
	assert.Nil(t, cmp.Provenance.Mosaicking, "null for the synthetic provider")
	assert.Equal(t, "synthetic", cmp.Provenance.Provider)
	assert.Equal(t, "CC0-1.0", cmp.Provenance.License)
	assert.Equal(t, []string{"synthetic-scene-0001", "synthetic-scene-0006"}, cmp.Provenance.SourceItemIds)
	assert.Equal(t, apigen.RenderParameters{Width: 128, Height: 128, BandCombination: apigen.TrueColor}, cmp.RenderParameters)
	assert.Equal(t, "synthetic-scene-0001", cmp.BeforeScene.ItemId)
	assert.Equal(t, "synthetic-scene-0006", cmp.AfterScene.ItemId)

	require.EqualValues(t, "succeeded", e.RunNext(t))
	job = e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Succeeded, job.State)
	assert.Equal(t, 1, job.Attempts)
	assert.NotNil(t, job.StartedAt)
	assert.NotNil(t, job.FinishedAt)
	assert.Nil(t, job.NextAttemptAt)
	require.NotNil(t, job.ComparisonUrl)
	assert.Equal(t, "/comparisons/"+queued.ComparisonId.String(), *job.ComparisonUrl)

	cmp, err = e.Service.GetComparison(bg, queued.ComparisonId)
	require.NoError(t, err)
	require.Len(t, cmp.Artifacts, 2)
	assert.Equal(t, apigen.Before, cmp.Artifacts[0].Role)
	assert.Equal(t, apigen.After, cmp.Artifacts[1].Role)
	require.NotNil(t, cmp.Provenance.RenderedAt)
	assert.Equal(t, time.UTC, cmp.Provenance.RenderedAt.Location())
	for _, a := range cmp.Artifacts {
		assert.Equal(t, 128, a.Width)
		assert.Equal(t, "/artifacts/"+a.Id.String(), a.Url)
		assert.Equal(t, apigen.EPSG4326, a.Crs)
		assert.Equal(t, apigen.Bounds{West: -93.305, South: 44.947, East: -93.295, North: 44.953}, a.Bounds)
		assert.Regexp(t, `^[0-9a-f]{64}$`, a.Sha256)
	}
	assert.Equal(t, cmp.BeforeScene.AcquiredAt, cmp.Artifacts[0].AcquiredAt)

	_, err = e.Service.GetJob(bg, uuid.New())
	_ = requireStatus(t, err, 404, domain.CodeNotFound)
	_, err = e.Service.GetComparison(bg, uuid.New())
	_ = requireStatus(t, err, 404, domain.CodeNotFound)
}

func TestReadArtifact(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	queued := e.Queued(t, "artifact")
	require.EqualValues(t, "succeeded", e.RunNext(t))
	cmp, err := e.Service.GetComparison(bg, queued.ComparisonId)
	require.NoError(t, err)

	data, sum, err := e.Service.ReadArtifact(bg, cmp.Artifacts[0].Id)
	require.NoError(t, err)
	assert.Equal(t, cmp.Artifacts[0].Sha256, sum)
	assert.Equal(t, "\x89PNG", string(data[:4]))

	_, _, err = e.Service.ReadArtifact(bg, uuid.New())
	_ = requireStatus(t, err, 404, domain.CodeNotFound)

	// A file that was removed behind the application's back is a 404, never a path error.
	var key string
	require.NoError(t, e.Pool.QueryRow(bg, "SELECT storage_key FROM artifacts WHERE id = $1", cmp.Artifacts[1].Id).Scan(&key))
	require.NoError(t, e.Store.Delete(key))
	_, _, err = e.Service.ReadArtifact(bg, cmp.Artifacts[1].Id)
	appErr := requireStatus(t, err, 404, domain.CodeNotFound)
	assert.NotContains(t, appErr.Detail, key)

	// A file whose bytes changed no longer matches its recorded digest: a safe 500.
	require.NoError(t, e.Pool.QueryRow(bg, "SELECT storage_key FROM artifacts WHERE id = $1", cmp.Artifacts[0].Id).Scan(&key))
	require.NoError(t, e.Store.Put(key, []byte("tampered")))
	_, _, err = e.Service.ReadArtifact(bg, cmp.Artifacts[0].Id)
	_ = requireStatus(t, err, 500, domain.CodeInternal)
}

// ---- reviews ---------------------------------------------------------------------------------

func TestReviewsAreAppendOnlyNewestFirstAndPaged(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	queued := e.Queued(t, "reviews")

	empty, err := e.Service.ListReviews(bg, queued.ComparisonId, 10, nil)
	require.NoError(t, err)
	assert.NotNil(t, empty.Items)
	assert.Empty(t, empty.Items)
	assert.Nil(t, empty.NextCursor)

	note := "a note"
	blank := ""
	var created []uuid.UUID
	for i := 0; i < 25; i++ {
		in := service.ReviewInput{ComparisonID: queued.ComparisonId, Decision: apigen.Uncertain}
		switch i % 3 {
		case 0:
			in.Note = &note
		case 1:
			in.Note = &blank
		}
		review, err := e.Service.CreateReview(bg, in)
		require.NoError(t, err)
		assert.Equal(t, "local-demo-user", review.ActorLabel)
		assert.Equal(t, in.Note, review.Note)
		assert.Equal(t, time.UTC, review.CreatedAt.Location())
		created = append([]uuid.UUID{review.Id}, created...)
	}

	cmp, err := e.Service.GetComparison(bg, queued.ComparisonId)
	require.NoError(t, err)
	assert.Equal(t, 25, cmp.ReviewCount)
	require.Len(t, cmp.Reviews, 20, "the comparison carries the first page only")
	for i, r := range cmp.Reviews {
		assert.Equal(t, created[i], r.Id)
	}

	var got []uuid.UUID
	var cursor *string
	sizes := []int{10, 10, 100}
	for _, size := range sizes {
		page, err := e.Service.ListReviews(bg, queued.ComparisonId, size, cursor)
		require.NoError(t, err)
		for _, r := range page.Items {
			got = append(got, r.Id)
		}
		cursor = page.NextCursor
		if cursor == nil {
			break
		}
	}
	assert.Equal(t, created, got)
	assert.Nil(t, cursor)

	// The cursor belongs to its comparison.
	other := e.Queued(t, "reviews-other")
	page, err := e.Service.ListReviews(bg, queued.ComparisonId, 5, nil)
	require.NoError(t, err)
	_, err = e.Service.ListReviews(bg, other.ComparisonId, 5, page.NextCursor)
	requireValidation(t, err, "cursor")

	_, err = e.Service.CreateReview(bg, service.ReviewInput{ComparisonID: uuid.New(), Decision: apigen.NoChange})
	_ = requireStatus(t, err, 404, domain.CodeNotFound)
	_, err = e.Service.ListReviews(bg, uuid.New(), 5, nil)
	_ = requireStatus(t, err, 404, domain.CodeNotFound)

	_, err = e.Pool.Exec(bg, "UPDATE reviews SET note = 'x'")
	require.Error(t, err, "the database rejects edits")
	_, err = e.Pool.Exec(bg, "DELETE FROM reviews")
	require.Error(t, err, "...and deletions")
}

// ---- health ----------------------------------------------------------------------------------

func TestReadiness(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	got := e.Service.Readiness(bg)
	assert.Equal(t, apigen.Ready, got.Status)
	assert.Equal(t, apigen.ReadinessDatabaseOk, got.Database)
	require.NotNil(t, got.SchemaVersion)
	assert.Equal(t, 3, *got.SchemaVersion)
	assert.Equal(t, 3, got.RequiredSchemaVersion)

	_, err := e.Pool.Exec(bg, "DELETE FROM goose_db_version WHERE version_id = 3")
	require.NoError(t, err)
	got = e.Service.Readiness(bg)
	assert.Equal(t, apigen.NotReady, got.Status, "an older schema is not ready")
	assert.Equal(t, apigen.ReadinessDatabaseOk, got.Database)
	assert.Equal(t, 2, *got.SchemaVersion)

	_, err = e.Pool.Exec(bg, "DROP TABLE goose_db_version")
	require.NoError(t, err)
	got = e.Service.Readiness(bg)
	assert.Equal(t, apigen.NotReady, got.Status)
	assert.Equal(t, 0, *got.SchemaVersion, "reachable but never migrated is version 0")

	e.Pool.Close()
	got = e.Service.Readiness(bg)
	assert.Equal(t, apigen.NotReady, got.Status)
	assert.Equal(t, apigen.ReadinessDatabaseUnavailable, got.Database)
	assert.Nil(t, got.SchemaVersion)
}

func TestClassify(t *testing.T) {
	assert.Equal(t, 404, service.Classify(fmt.Errorf("wrapped: %w", domain.NotFound("x"))).Status)
	assert.Equal(t, 503, service.Classify(context.DeadlineExceeded).Status)
	assert.Equal(t, 503, service.Classify(context.Canceled).Status)
	assert.Equal(t, 500, service.Classify(errors.New("boom")).Status)
	assert.True(t, strings.Contains(service.Classify(errors.New("boom")).Detail, "unexpected"))
}
