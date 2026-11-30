package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/httpapi"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/logging"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/service"
	"github.com/awelters/sitewatch/services/api-go/internal/storage"
)

var fixturesDir = "../../../../fixtures/planet"

const poly = `{"type":"Polygon","coordinates":[[[-93.305,44.947],[-93.295,44.947],[-93.295,44.953],[-93.305,44.953],[-93.305,44.947]]]}`

// reply is a recorded HTTP answer.
type reply struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r reply) problem(t *testing.T) apigen.Problem {
	t.Helper()
	var p apigen.Problem
	require.NoError(t, json.Unmarshal(r.Body, &p), string(r.Body))
	return p
}

func (r reply) pointers(t *testing.T) []string {
	t.Helper()
	p := r.problem(t)
	if p.Errors == nil {
		return nil
	}
	var out []string
	for _, e := range *p.Errors {
		out = append(out, e.Pointer)
	}
	return out
}

// do sends a request and enforces the error model on every non-2xx answer: application/problem+json
// whose status equals the HTTP status, with a request id.
func do(t *testing.T, srv *httptest.Server, method, path string, body any, headers ...string) reply {
	t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(b)
	case []byte:
		reader = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		require.NoError(t, err)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, srv.URL+path, reader)
	require.NoError(t, err)
	if reader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	got := reply{Status: resp.StatusCode, Header: resp.Header, Body: data}
	assert.NotEmpty(t, resp.Header.Get("X-Request-Id"), "every response carries a request id")
	// A 503 readiness answer is the Readiness schema by contract; HEAD has no body to inspect.
	if resp.StatusCode >= 300 && method != http.MethodHead && path != "/health/ready" {
		assert.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "application/problem+json"),
			"%s %s: error content type %q", method, path, resp.Header.Get("Content-Type"))
		p := got.problem(t)
		assert.Equal(t, resp.StatusCode, p.Status, "Problem.status equals the HTTP status")
		assert.Equal(t, resp.Header.Get("X-Request-Id"), p.RequestId)
		assert.True(t, p.Code.Valid(), string(p.Code))
		assert.NotEmpty(t, p.Title)
	}
	return got
}

func newService(t *testing.T, pool *pgxpool.Pool, provider planet.Provider) *service.Service {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	if provider == nil {
		fake, err := planet.NewFake(fixturesDir)
		require.NoError(t, err)
		provider = fake
	}
	return service.New(pool, service.Options{
		Provider: provider, Store: store, ReadinessTimeout: 400 * time.Millisecond,
		Logger: logging.New(io.Discard, "error"),
	})
}

// unreachableServer serves the API over a pool that cannot connect: everything that does not need
// the database must still work.
func unreachableServer(t *testing.T) *httptest.Server {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://nobody:nothing@127.0.0.1:1/none?connect_timeout=1")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	srv := httptest.NewServer(httpapi.NewHandler(newService(t, pool, nil), httpapi.Options{Logger: logging.New(io.Discard, "error")}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLivenessNeverNeedsTheDatabase(t *testing.T) {
	srv := unreachableServer(t)
	r := do(t, srv, http.MethodGet, "/health/live", nil)
	assert.Equal(t, 200, r.Status)
	assert.JSONEq(t, `{"status":"ok"}`, string(r.Body))
	assert.Contains(t, r.Header.Get("Content-Type"), "application/json")
}

func TestReadinessIsBoundedAndHonestWithoutADatabase(t *testing.T) {
	srv := unreachableServer(t)
	begun := time.Now()
	r := do(t, srv, http.MethodGet, "/health/ready", nil)
	assert.Less(t, time.Since(begun), 3*time.Second)
	assert.Equal(t, 503, r.Status)
	assert.Equal(t, "no-store", r.Header.Get("Cache-Control"))
	var got apigen.Readiness
	require.NoError(t, json.Unmarshal(r.Body, &got))
	assert.Equal(t, apigen.NotReady, got.Status)
	assert.Equal(t, apigen.ReadinessDatabaseUnavailable, got.Database)
	assert.Nil(t, got.SchemaVersion)
	assert.Equal(t, 3, got.RequiredSchemaVersion)
	assert.Contains(t, string(r.Body), `"schemaVersion":null`)
}

func TestDatabaseOutageIsARetryable503(t *testing.T) {
	srv := unreachableServer(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/sites"},
		{http.MethodGet, "/sites/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10"},
		{http.MethodGet, "/jobs/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10"},
		{http.MethodGet, "/comparisons/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10"},
		{http.MethodGet, "/artifacts/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10"},
	} {
		r := do(t, srv, tc.method, tc.path, nil)
		assert.Equal(t, 503, r.Status, tc.path)
		p := r.problem(t)
		assert.Equal(t, apigen.ProblemCodeUnavailable, p.Code)
		require.NotNil(t, p.RetryAfterSeconds)
		assert.Equal(t, 5, *p.RetryAfterSeconds)
		assert.Equal(t, "5", r.Header.Get("Retry-After"))
		assert.NotContains(t, string(r.Body), "127.0.0.1", "no connection details in the answer")
		assert.NotContains(t, string(r.Body), "nothing", "no credentials in the answer")
	}
	r := do(t, srv, http.MethodPost, "/sites", map[string]any{"name": "x", "geometry": json.RawMessage(poly)})
	assert.Equal(t, 503, r.Status)
}

func TestUnknownRouteAndWrongMethodAreProblems(t *testing.T) {
	srv := unreachableServer(t)
	r := do(t, srv, http.MethodGet, "/nope", nil)
	assert.Equal(t, 404, r.Status)
	assert.Equal(t, apigen.ProblemCodeNotFound, r.problem(t).Code)

	r = do(t, srv, http.MethodGet, "/sites/", nil)
	assert.Equal(t, 404, r.Status, "no trailing-slash redirects")

	r = do(t, srv, http.MethodGet, "/api/sites", nil)
	assert.Equal(t, 404, r.Status, "the /api prefix is stripped by the proxy, not served here")

	for _, tc := range []struct {
		method, path, allow string
	}{
		{http.MethodDelete, "/sites", "GET, POST"},
		{http.MethodPut, "/sites/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10", "GET"},
		{http.MethodPost, "/jobs/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10", "GET"},
		{http.MethodGet, "/comparisons", "POST"},
		{http.MethodPatch, "/comparisons/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10/reviews", "GET, POST"},
		{http.MethodPost, "/health/live", "GET"},
		{http.MethodHead, "/health/ready", "GET"},
		{http.MethodDelete, "/artifacts/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10", "GET"},
	} {
		r := do(t, srv, tc.method, tc.path, nil)
		assert.Equal(t, 405, r.Status, tc.method+" "+tc.path)
		assert.Equal(t, tc.allow, r.Header.Get("Allow"), tc.method+" "+tc.path)
		if tc.method != http.MethodHead {
			p := r.problem(t)
			assert.Equal(t, apigen.ProblemCodeValidationFailed, p.Code)
			require.NotNil(t, p.Instance)
			assert.Equal(t, tc.path, *p.Instance)
		}
	}
}

func TestRequestIDEchoRules(t *testing.T) {
	srv := unreachableServer(t)
	valid := []string{"req-12345", "ABCDEFGH", "a.b_c-d.e1", strings.Repeat("x", 128)}
	for _, id := range valid {
		r := do(t, srv, http.MethodGet, "/nope", nil, "X-Request-Id", id)
		assert.Equal(t, id, r.Header.Get("X-Request-Id"))
		assert.Equal(t, id, r.problem(t).RequestId)
	}
	for _, id := range []string{"short", strings.Repeat("x", 129), "has space 123", "semi;colon-123", "caf\u00e9-12345"} {
		r := do(t, srv, http.MethodGet, "/nope", nil, "X-Request-Id", id)
		assert.NotEqual(t, id, r.Header.Get("X-Request-Id"), id)
		assert.Regexp(t, `^[0-9a-f]{32}$`, r.Header.Get("X-Request-Id"))
	}
	// A duplicated header is ambiguous: a fresh id is generated.
	r := do(t, srv, http.MethodGet, "/nope", nil, "X-Request-Id", "req-first-1", "X-Request-Id", "req-second-2")
	assert.Regexp(t, `^[0-9a-f]{32}$`, r.Header.Get("X-Request-Id"))
	// Two requests never share a generated id.
	a := do(t, srv, http.MethodGet, "/nope", nil).Header.Get("X-Request-Id")
	b := do(t, srv, http.MethodGet, "/nope", nil).Header.Get("X-Request-Id")
	assert.NotEqual(t, a, b)
}

func TestPathIDsMustBeHyphenatedUUIDs(t *testing.T) {
	srv := unreachableServer(t)
	for _, tc := range []struct{ path, pointer string }{
		{"/sites/not-a-uuid", "siteId"},
		{"/sites/7b1f0c523d1e4a469f430a5f2b6c1e10", "siteId"}, // 32 hex digits without hyphens
		{"/sites/urn:uuid:7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10", "siteId"},
		{"/sites/%7B7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10%7D", "siteId"},
		{"/jobs/xyz", "jobId"},
		{"/comparisons/xyz", "comparisonId"},
		{"/comparisons/xyz/reviews", "comparisonId"},
		{"/artifacts/xyz", "artifactId"},
	} {
		r := do(t, srv, http.MethodGet, tc.path, nil)
		assert.Equal(t, 400, r.Status, tc.path)
		assert.Equal(t, []string{tc.pointer}, r.pointers(t), tc.path)
	}
}

func TestListParametersAreValidated(t *testing.T) {
	srv := unreachableServer(t)
	id := "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10"
	for _, path := range []string{"/sites", "/comparisons/" + id + "/reviews"} {
		for _, tc := range []struct{ query, pointer string }{
			{"limit=0", "limit"}, {"limit=101", "limit"}, {"limit=abc", "limit"}, {"limit=-1", "limit"},
			{"limit=1.5", "limit"}, {"limit=", "limit"}, {"limit=1&limit=2", "limit"},
			{"cursor=", "cursor"}, {"cursor=" + strings.Repeat("a", 513), "cursor"}, {"cursor=a&cursor=b", "cursor"},
			{"limit=%E0%A4%A", "limit"}, // broken percent-encoding is kept as text, not dropped
		} {
			r := do(t, srv, http.MethodGet, path+"?"+tc.query, nil)
			assert.Equal(t, 400, r.Status, path+"?"+tc.query)
			assert.Equal(t, []string{tc.pointer}, r.pointers(t), path+"?"+tc.query)
		}
		// A cursor that is well-formed text but not ours is a cursor problem, not a server error.
		r := do(t, srv, http.MethodGet, path+"?cursor=not-a-real-cursor", nil)
		assert.Equal(t, 400, r.Status)
		assert.Equal(t, []string{"cursor"}, r.pointers(t))
	}
}

func TestSiteCreateValidation(t *testing.T) {
	srv := unreachableServer(t)
	ring := func(coords string) string { return `{"type":"Polygon","coordinates":[` + coords + `]}` }
	cases := []struct {
		name    string
		body    string
		pointer string // first expected pointer; "" means any 400 without a pointer
	}{
		{"malformed JSON", `{`, ""},
		{"empty body", ``, ""},
		{"blank body", " \n ", ""},
		{"array body", `[]`, ""},
		{"string body", `"x"`, ""},
		{"null body", `null`, ""},
		{"trailing garbage", `{"name":"x","geometry":` + poly + `} {}`, ""},
		{"invalid UTF-8", "{\"name\":\"\xff\",\"geometry\":" + poly + `}`, ""},
		{"missing name", `{"geometry":` + poly + `}`, "/name"},
		{"empty name", `{"name":"","geometry":` + poly + `}`, "/name"},
		{"121-character name", `{"name":"` + strings.Repeat("n", 121) + `","geometry":` + poly + `}`, "/name"},
		{"null name", `{"name":null,"geometry":` + poly + `}`, "/name"},
		{"numeric name", `{"name":5,"geometry":` + poly + `}`, "/name"},
		{"NUL in name", `{"name":"a\u0000b","geometry":` + poly + `}`, "/name"},
		{"lone surrogate in name", `{"name":"a\ud800b","geometry":` + poly + `}`, "/name"},
		{"lone low surrogate", `{"name":"a\udc00b","geometry":` + poly + `}`, "/name"},
		{"description of 1001", `{"name":"x","description":"` + strings.Repeat("d", 1001) + `","geometry":` + poly + `}`, "/description"},
		{"numeric description", `{"name":"x","description":1,"geometry":` + poly + `}`, "/description"},
		{"unknown property", `{"name":"x","owner":"y","geometry":` + poly + `}`, "/owner"},
		{"case-different key is unknown", `{"Name":"x","name":"y","geometry":` + poly + `}`, "/Name"},
		{"unknown key with a slash", `{"name":"x","a/b":1,"geometry":` + poly + `}`, "/a~1b"},
		{"missing geometry", `{"name":"x"}`, "/geometry"},
		{"null geometry", `{"name":"x","geometry":null}`, "/geometry"},
		{"string geometry", `{"name":"x","geometry":"POINT(0 0)"}`, "/geometry"},
		{"point", `{"name":"x","geometry":{"type":"Point","coordinates":[0,0]}}`, "/geometry/type"},
		{"unclosed ring", `{"name":"x","geometry":` + ring(`[[0,0],[1,0],[1,1],[0,1],[0.5,0.5]]`) + `}`, "/geometry/coordinates/0"},
		{"three positions", `{"name":"x","geometry":` + ring(`[[0,0],[1,0],[0,0]]`) + `}`, "/geometry/coordinates/0"},
		{"3D position", `{"name":"x","geometry":` + ring(`[[0,0,1],[1,0,1],[1,1,1],[0,0,1]]`) + `}`, "/geometry/coordinates/0/0"},
		{"string coordinate", `{"name":"x","geometry":` + ring(`[["0",0],[1,0],[1,1],[0,0]]`) + `}`, "/geometry/coordinates/0/0/0"},
		{"longitude 190", `{"name":"x","geometry":` + ring(`[[190,10],[191,10],[191,11],[190,10]]`) + `}`, "/geometry/coordinates/0/0"},
		{"latitude 91", `{"name":"x","geometry":` + ring(`[[0,91],[1,91],[1,92],[0,91]]`) + `}`, "/geometry/coordinates/0/0"},
		{"antimeridian edge", `{"name":"x","geometry":` + ring(`[[179.95,10],[-179.95,10],[-179.95,10.05],[179.95,10]]`) + `}`, "/geometry/coordinates/0"},
		{"empty multipolygon", `{"name":"x","geometry":{"type":"MultiPolygon","coordinates":[]}}`, "/geometry/coordinates"},
		{"body over 1 MiB", `{"name":"x","geometry":` + poly + `,"padding":"` + strings.Repeat("a", 1500000) + `"}`, ""},
	}
	for _, tc := range cases {
		r := do(t, srv, http.MethodPost, "/sites", tc.body)
		require.Equal(t, 400, r.Status, tc.name)
		p := r.problem(t)
		assert.Equal(t, apigen.ProblemCodeValidationFailed, p.Code, tc.name)
		if tc.pointer == "" {
			assert.Nil(t, p.Errors, tc.name+": no pointer for a whole-document problem")
			assert.NotNil(t, p.Detail, tc.name)
		} else {
			assert.Contains(t, r.pointers(t), tc.pointer, tc.name)
		}
	}
}

func TestSiteCreateReportsEveryStructuralIssueAtOnce(t *testing.T) {
	srv := unreachableServer(t)
	r := do(t, srv, http.MethodPost, "/sites", `{"name":"","description":5,"extra":1,"geometry":null}`)
	require.Equal(t, 400, r.Status)
	assert.ElementsMatch(t, []string{"/name", "/description", "/geometry", "/extra"}, r.pointers(t))
}

func TestOversizedBodiesAreDrainedSoTheClientSeesTheAnswer(t *testing.T) {
	srv := unreachableServer(t)
	big := bytes.Repeat([]byte("a"), 5<<20)
	// Unknown length (chunked) and a declared length over the cap both get a 400, not a reset.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/sites", io.NopCloser(bytes.NewReader(big)))
	require.NoError(t, err)
	req.ContentLength = -1
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, 400, resp.StatusCode)

	r := do(t, srv, http.MethodPost, "/sites", big)
	assert.Equal(t, 400, r.Status)
	assert.Contains(t, *r.problem(t).Detail, "1 MiB")
}

func TestSceneSearchValidation(t *testing.T) {
	srv := unreachableServer(t)
	id := "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10"
	path := "/sites/" + id + "/scene-searches"
	good := func(extra string) string {
		return `{"startTime":"2022-05-01T00:00:00Z","endTime":"2022-05-02T00:00:00Z"` + extra + `}`
	}
	cases := []struct{ name, body, pointer string }{
		{"missing startTime", `{"endTime":"2022-05-02T00:00:00Z"}`, "/startTime"},
		{"missing endTime", `{"startTime":"2022-05-02T00:00:00Z"}`, "/endTime"},
		{"time without a zone", `{"startTime":"2022-05-01T00:00:00","endTime":"2022-05-02T00:00:00Z"}`, "/startTime"},
		{"date only", `{"startTime":"2022-05-01","endTime":"2022-05-02"}`, "/startTime"},
		{"numeric time", `{"startTime":1651363200,"endTime":"2022-05-02T00:00:00Z"}`, "/startTime"},
		{"null time", `{"startTime":null,"endTime":"2022-05-02T00:00:00Z"}`, "/startTime"},
		{"limit 0", good(`,"limit":0`), "/limit"},
		{"limit 51", good(`,"limit":51`), "/limit"},
		{"limit string", good(`,"limit":"20"`), "/limit"},
		{"limit fraction", good(`,"limit":20.5`), "/limit"},
		{"limit exponent", good(`,"limit":2e1`), "/limit"},
		{"limit null", good(`,"limit":null`), "/limit"},
		{"maxCloudCover 101", good(`,"maxCloudCover":101`), "/maxCloudCover"},
		{"maxCloudCover negative", good(`,"maxCloudCover":-0.1`), "/maxCloudCover"},
		{"maxCloudCover string", good(`,"maxCloudCover":"5"`), "/maxCloudCover"},
		{"maxCloudCover null", good(`,"maxCloudCover":null`), "/maxCloudCover"},
		{"empty cursor", good(`,"cursor":""`), "/cursor"},
		{"cursor too long", good(`,"cursor":"` + strings.Repeat("c", 513) + `"`), "/cursor"},
		{"garbage cursor", good(`,"cursor":"garbage"`), "/cursor"},
		{"end before start", `{"startTime":"2022-10-31T00:00:00Z","endTime":"2022-05-01T00:00:00Z"}`, "/endTime"},
		{"end equal to start", `{"startTime":"2022-05-01T00:00:00Z","endTime":"2022-05-01T00:00:00Z"}`, "/endTime"},
		{"367 days", `{"startTime":"2022-01-01T00:00:00Z","endTime":"2023-01-03T00:00:00Z"}`, "/endTime"},
		{"unknown property", good(`,"provider":"planet"`), "/provider"},
	}
	for _, tc := range cases {
		r := do(t, srv, http.MethodPost, path, tc.body)
		require.Equal(t, 400, r.Status, tc.name)
		assert.Contains(t, r.pointers(t), tc.pointer, tc.name)
	}
}

func TestTimestampsAreRFC3339WithAZone(t *testing.T) {
	srv := unreachableServer(t)
	path := "/sites/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10/scene-searches"
	for _, valid := range []string{
		"2022-05-01T00:00:00Z", "2022-05-01t00:00:00z", "2022-05-01T00:00:00.123456Z", "2022-05-01T02:00:00+02:00", "2022-05-01T00:00:00-00:00",
	} {
		r := do(t, srv, http.MethodPost, path, `{"startTime":"`+valid+`","endTime":"2022-06-01T00:00:00Z"}`)
		assert.Equal(t, 503, r.Status, valid+": validation passes and the (unreachable) database is reached")
	}
	for _, invalid := range []string{
		"2022-05-01T00:00:00", "2022-05-01", "2022-05-01 00:00:00Z", "2022-05-01T00:00:00+0200", "2022-05-01T00:00Z", "yesterday", "",
		"2022-02-30T00:00:00Z", "2022-05-01T24:00:00Z", " 2022-05-01T00:00:00Z",
	} {
		r := do(t, srv, http.MethodPost, path, `{"startTime":"`+invalid+`","endTime":"2022-06-01T00:00:00Z"}`)
		require.Equal(t, 400, r.Status, invalid)
		assert.Equal(t, []string{"/startTime"}, r.pointers(t), invalid)
	}
}

func TestSurrogatePairsAndEscapedBackslashesAreValidText(t *testing.T) {
	srv := unreachableServer(t)
	for _, name := range []string{`emoji \ud83d\ude00`, `back\\ud800slash`, `plain \u00e9`} {
		r := do(t, srv, http.MethodPost, "/sites", `{"name":"`+name+`","geometry":`+poly+`}`)
		assert.Equal(t, 503, r.Status, name)
	}
}

func TestComparisonCreateValidationOrder(t *testing.T) {
	srv := unreachableServer(t)
	a, b, c := "7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10", "0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01", "0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f04"
	body := `{"siteId":"` + a + `","beforeSceneId":"` + b + `","afterSceneId":"` + c + `"}`

	// The header is checked first, even when the body is also bad.
	for _, tc := range []struct {
		name    string
		headers []string
	}{
		{"missing", nil},
		{"short", []string{"Idempotency-Key", "short"}},
		{"space", []string{"Idempotency-Key", "has a space 1"}},
		{"too long", []string{"Idempotency-Key", strings.Repeat("k", 129)}},
		{"bad character", []string{"Idempotency-Key", "slash/in/key-1"}},
		{"duplicated", []string{"Idempotency-Key", "dup-key-1111", "Idempotency-Key", "dup-key-2222"}},
		{"empty", []string{"Idempotency-Key", ""}},
	} {
		r := do(t, srv, http.MethodPost, "/comparisons", `not json`, tc.headers...)
		require.Equal(t, 400, r.Status, tc.name)
		assert.Equal(t, []string{"Idempotency-Key"}, r.pointers(t), tc.name)
	}

	valid := []string{"Idempotency-Key", "valid-key-1234"}
	cases := []struct{ name, body, pointer string }{
		{"missing siteId", `{"beforeSceneId":"` + b + `","afterSceneId":"` + c + `"}`, "/siteId"},
		{"siteId not a UUID", `{"siteId":"nope","beforeSceneId":"` + b + `","afterSceneId":"` + c + `"}`, "/siteId"},
		{"unhyphenated UUID", `{"siteId":"7b1f0c523d1e4a469f430a5f2b6c1e10","beforeSceneId":"` + b + `","afterSceneId":"` + c + `"}`, "/siteId"},
		{"numeric id", `{"siteId":5,"beforeSceneId":"` + b + `","afterSceneId":"` + c + `"}`, "/siteId"},
		{"null id", `{"siteId":null,"beforeSceneId":"` + b + `","afterSceneId":"` + c + `"}`, "/siteId"},
		{"unknown property", `{"siteId":"` + a + `","beforeSceneId":"` + b + `","afterSceneId":"` + c + `","force":true}`, "/force"},
	}
	for _, tc := range cases {
		r := do(t, srv, http.MethodPost, "/comparisons", tc.body, valid...)
		require.Equal(t, 400, r.Status, tc.name)
		assert.Contains(t, r.pointers(t), tc.pointer, tc.name)
	}
	// Upper-case UUIDs are accepted by validation (the database is reached, and is down: 503).
	upper := `{"siteId":"` + strings.ToUpper(a) + `","beforeSceneId":"` + strings.ToUpper(b) + `","afterSceneId":"` + strings.ToUpper(c) + `"}`
	r := do(t, srv, http.MethodPost, "/comparisons", upper, valid...)
	assert.Equal(t, 503, r.Status)
	_ = body
}

func TestReviewCreateValidation(t *testing.T) {
	srv := unreachableServer(t)
	path := "/comparisons/7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10/reviews"
	for _, tc := range []struct{ name, body, pointer string }{
		{"invalid decision", `{"decision":"approved"}`, "/decision"},
		{"missing decision", `{"note":"x"}`, "/decision"},
		{"null decision", `{"decision":null}`, "/decision"},
		{"numeric decision", `{"decision":1}`, "/decision"},
		{"note of 2001", `{"decision":"uncertain","note":"` + strings.Repeat("n", 2001) + `"}`, "/note"},
		{"numeric note", `{"decision":"uncertain","note":5}`, "/note"},
		{"unknown property", `{"decision":"uncertain","actorLabel":"x"}`, "/actorLabel"},
	} {
		r := do(t, srv, http.MethodPost, path, tc.body)
		require.Equal(t, 400, r.Status, tc.name)
		assert.Contains(t, r.pointers(t), tc.pointer, tc.name)
	}
	// null and omitted notes are valid (and reach the database, which is down here).
	for _, body := range []string{`{"decision":"uncertain"}`, `{"decision":"uncertain","note":null}`, `{"decision":"no_change","note":""}`} {
		r := do(t, srv, http.MethodPost, path, body)
		assert.Equal(t, 503, r.Status, body)
	}
}

func TestPanicsBecomeSafeProblems(t *testing.T) {
	handler := httpapi.RecoverForTest(func(http.ResponseWriter, *http.Request) { panic("boom: password=hunter2") })
	srv := httptest.NewServer(handler)
	defer srv.Close()
	r := do(t, srv, http.MethodGet, "/x", nil)
	assert.Equal(t, 500, r.Status)
	assert.Equal(t, apigen.ProblemCodeInternalError, r.problem(t).Code)
	assert.NotContains(t, string(r.Body), "hunter2")
	assert.NotContains(t, string(r.Body), "boom")
}
