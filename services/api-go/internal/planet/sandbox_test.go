package planet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
)

const (
	testSecret = "s3cret-client-value"
	testToken  = "tok-abcdef-123456"
)

func reply(status int, body string, headers ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

// recorded is one request the mock saw; the body is read before the handler runs.
type recorded struct {
	URL     *url.URL
	Header  http.Header
	Body    []byte
	Context context.Context
}

type mock struct {
	mu       sync.Mutex
	requests []recorded
	handler  func(n int, r recorded) (*http.Response, error)
	sleeps   []time.Duration
	now      time.Time
	logs     bytes.Buffer
}

func (m *mock) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	m.mu.Lock()
	rec := recorded{URL: r.URL, Header: r.Header.Clone(), Body: body, Context: r.Context()}
	m.requests = append(m.requests, rec)
	n := len(m.requests)
	m.mu.Unlock()
	return m.handler(n, rec)
}

func (m *mock) count(path string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	total := 0
	for _, r := range m.requests {
		if r.URL.Path == path {
			total++
		}
	}
	return total
}

func tokenOK(extra string) *http.Response {
	return reply(200, fmt.Sprintf(`{"access_token":%q,"expires_in":3600%s}`, testToken, extra))
}

func newSandbox(t *testing.T, handler func(n int, r recorded) (*http.Response, error), opts SandboxOptions) (*Sandbox, *mock) {
	t.Helper()
	m := &mock{handler: handler, now: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)}
	if opts.Sleep == nil {
		opts.Sleep = func(_ context.Context, d time.Duration) error {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.sleeps = append(m.sleeps, d)
			return nil
		}
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { m.mu.Lock(); defer m.mu.Unlock(); return m.now }
	}
	opts.Logger = slog.New(slog.NewJSONHandler(&m.logs, nil))
	client := &http.Client{Transport: m, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return NewSandbox(client, NewCredentials("client-id-value", testSecret), opts), m
}

const squareFootprint = `{"type":"Polygon","coordinates":[[[-93.31,44.94],[-93.29,44.94],[-93.29,44.96],[-93.31,44.96],[-93.31,44.94]]]}`

func feature(id, datetime, geometry string) string {
	return fmt.Sprintf(`{"type":"Feature","id":%q,"properties":{"datetime":%q},"geometry":%s}`, id, datetime, geometry)
}

func catalog(features string, next string) string {
	ctx := ""
	if next != "" {
		ctx = fmt.Sprintf(`,"context":{"next":%s}`, next)
	}
	return fmt.Sprintf(`{"type":"FeatureCollection","features":[%s]%s}`, features, ctx)
}

var siteGeometry = `{"type":"MultiPolygon","coordinates":[[[[-93.305,44.947],[-93.295,44.947],[-93.295,44.953],[-93.305,44.953],[-93.305,44.947]]]]}`

func searchQuery() SearchQuery {
	return SearchQuery{
		SiteName:        "my private site name",
		GeometryGeoJSON: siteGeometry,
		Start:           time.Date(2022, 5, 1, 0, 0, 0, 0, time.FixedZone("x", 7200)),
		End:             time.Date(2022, 10, 31, 23, 59, 59, 0, time.UTC),
	}
}

func asPlanetError(t *testing.T, err error) *Error {
	t.Helper()
	var perr *Error
	require.ErrorAs(t, err, &perr)
	return perr
}

func TestSandboxDescriptor(t *testing.T) {
	s, _ := newSandbox(t, nil, SandboxOptions{RenderPixels: 64})
	d := s.Descriptor()
	assert.Equal(t, "planet", d.Name)
	assert.Equal(t, "byoc-28eef896-9632-4546-a99e-cea34d74b21e", d.Collection)
	assert.Equal(t, "planet_sandbox", d.DataMode)
	assert.Equal(t, "CC-BY-NC-4.0", d.License)
	assert.Equal(t, "SIMPLE", d.Mosaicking)
	assert.Contains(t, d.Attribution, "CC BY-NC 4.0")
	assert.Contains(t, d.Attribution, "Planet Sandbox Data")
	assert.Equal(t, 64, d.RenderWidth)
	assert.Equal(t, 64, d.RenderHeight)
}

func TestSandboxSearchPagesAndNormalizes(t *testing.T) {
	pages := []string{
		catalog(feature("scene-a", "2022-06-01T10:00:00Z", squareFootprint)+","+
			feature("scene-b", "2022-06-02T10:00:00+02:00", `{"type":"MultiPolygon","coordinates":[[[[0,0],[1,0],[1,1],[0,0]]]]}`)+","+
			feature("", "2022-06-03T10:00:00Z", squareFootprint)+","+ // no id: skipped
			feature("no-zone", "2022-06-03T10:00:00", squareFootprint)+","+ // naive time: skipped
			feature("point", "2022-06-03T10:00:00Z", `{"type":"Point","coordinates":[0,0]}`)+","+
			`"not an object"`, "7"),
		catalog(feature("scene-a", "2022-06-01T10:00:00Z", squareFootprint)+","+ // duplicate id: kept once
			feature("scene-c", "2022-06-04T10:00:00Z", squareFootprint), `"opaque-token"`),
		catalog(feature("scene-d", "2022-06-05T10:00:00Z", squareFootprint), ""),
	}
	var catalogBodies []map[string]any
	s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		switch r.URL.Path {
		case tokenPath:
			return tokenOK(""), nil
		case catalogPath:
			var body map[string]any
			require.NoError(t, json.Unmarshal(r.Body, &body))
			catalogBodies = append(catalogBodies, body)
			return reply(200, pages[len(catalogBodies)-1]), nil
		}
		return reply(404, ""), nil
	}, SandboxOptions{})

	got, err := s.Search(context.Background(), searchQuery())
	require.NoError(t, err)

	ids := make([]string, len(got))
	for i, c := range got {
		ids[i] = c.ItemID
		assert.Nil(t, c.CloudCover, "the catalog has no scene-level cloud cover")
		assert.Equal(t, time.UTC, c.AcquiredAt.Location())
		assert.Contains(t, c.FootprintGeoJSON, `"MultiPolygon"`)
	}
	assert.Equal(t, []string{"scene-a", "scene-b", "scene-c", "scene-d"}, ids)
	assert.Equal(t, time.Date(2022, 6, 2, 8, 0, 0, 0, time.UTC), got[1].AcquiredAt)
	assert.JSONEq(t, `{"type":"MultiPolygon","coordinates":[[[[-93.31,44.94],[-93.29,44.94],[-93.29,44.96],[-93.31,44.96],[-93.31,44.94]]]]}`, got[0].FootprintGeoJSON)

	require.Len(t, catalogBodies, 3)
	first := catalogBodies[0]
	assert.Equal(t, []any{SandboxCollection}, first["collections"])
	assert.Equal(t, "2022-04-30T22:00:00Z/2022-10-31T23:59:59Z", first["datetime"], "interval is sent in UTC")
	assert.EqualValues(t, 100, first["limit"])
	assert.NotContains(t, first, "next")
	assert.JSONEq(t, siteGeometry, mustJSON(t, first["intersects"]))
	assert.EqualValues(t, 7, catalogBodies[1]["next"], "an integer token is echoed as an integer")
	assert.Equal(t, "opaque-token", catalogBodies[2]["next"], "a string token is echoed as a string")

	// Headers: Catalog needs geo+json; the bearer token is sent only to the vendor host.
	for _, r := range m.requests {
		assert.Equal(t, "services.sentinel-hub.com", r.URL.Host)
		assert.Equal(t, "https", r.URL.Scheme)
		if r.URL.Path == catalogPath {
			assert.Equal(t, "application/geo+json", r.Header.Get("Accept"))
			assert.Equal(t, "Bearer "+testToken, r.Header.Get("Authorization"))
			assert.NotContains(t, string(r.Body), "my private site name", "user text never reaches the vendor")
		}
	}
	assert.Equal(t, 1, m.count(tokenPath), "the token is cached across pages")
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func TestSandboxTokenRequestUsesClientCredentials(t *testing.T) {
	s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return tokenOK(""), nil
		}
		return reply(200, catalog("", "")), nil
	}, SandboxOptions{})
	_, err := s.Search(context.Background(), searchQuery())
	require.NoError(t, err)

	token := m.requests[0]
	assert.Equal(t, "application/x-www-form-urlencoded", token.Header.Get("Content-Type"))
	form, err := url.ParseQuery(string(token.Body))
	require.NoError(t, err)
	assert.Equal(t, "client_credentials", form.Get("grant_type"))
	assert.Equal(t, "client-id-value", form.Get("client_id"))
	assert.Equal(t, testSecret, form.Get("client_secret"))
	assert.Empty(t, token.Header.Get("Authorization"))
}

func TestSandboxSearchTooManyScenes(t *testing.T) {
	s, _ := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return tokenOK(""), nil
		}
		return reply(200, catalog(feature("x", "2022-06-01T10:00:00Z", squareFootprint), "1")), nil
	}, SandboxOptions{MaxPages: 3})
	_, err := s.Search(context.Background(), searchQuery())
	require.ErrorIs(t, err, ErrTooManyScenes)
}

func TestSandboxSearchRejectsUnusableCatalogAnswers(t *testing.T) {
	for name, body := range map[string]string{
		"not json":          `<html>`,
		"no features":       `{"type":"FeatureCollection"}`,
		"features not list": `{"features":"x"}`,
	} {
		s, _ := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
			if r.URL.Path == tokenPath {
				return tokenOK(""), nil
			}
			return reply(200, body), nil
		}, SandboxOptions{})
		_, err := s.Search(context.Background(), searchQuery())
		assert.Equal(t, CodeUpstreamUnavailable, asPlanetError(t, err).Code, name)
	}
}

func TestSandboxStatusMapping(t *testing.T) {
	cases := []struct {
		status    int
		rendering bool
		code      FailureCode
		calls     int // catalog/process calls made (retryable statuses are retried twice)
	}{
		{401, false, CodeUpstreamDenied, 2}, // the second call follows one re-authentication
		{403, false, CodeUpstreamDenied, 2},
		{429, false, CodeUpstreamRateLimited, 3},
		{408, false, CodeUpstreamTimeout, 3},
		{504, false, CodeUpstreamTimeout, 3},
		{500, false, CodeUpstreamUnavailable, 3},
		{503, true, CodeUpstreamUnavailable, 3},
		{404, false, CodeUpstreamUnavailable, 3}, // unexpected statuses map to "unavailable", which is retryable
		{400, false, CodeUpstreamUnavailable, 3},
		{404, true, CodeProcessingFailed, 1},
		{400, true, CodeProcessingFailed, 1},
		{302, true, CodeProcessingFailed, 1},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("%d rendering=%v", tc.status, tc.rendering)
		path := catalogPath
		if tc.rendering {
			path = processPath
		}
		s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
			if r.URL.Path == tokenPath {
				return tokenOK(""), nil
			}
			return reply(tc.status, "SECRET-BODY-"+testToken, "Location", "https://evil.example/"), nil
		}, SandboxOptions{})

		var err error
		if tc.rendering {
			_, err = s.Render(context.Background(), RenderRequest{ItemID: "x", AcquiredAt: time.Now(), Width: 4, Height: 4})
		} else {
			_, err = s.Search(context.Background(), searchQuery())
		}
		perr := asPlanetError(t, err)
		assert.Equal(t, tc.code, perr.Code, name)
		assert.Equal(t, tc.calls, m.count(path), name)
		assert.NotContains(t, err.Error(), "SECRET-BODY", name)
		assert.NotContains(t, m.logs.String(), "SECRET-BODY", name)
		assert.NotContains(t, m.logs.String(), testToken, name)
		assert.NotContains(t, m.logs.String(), testSecret, name)
		for _, r := range m.requests {
			assert.Equal(t, "services.sentinel-hub.com", r.URL.Host, "a redirect is never followed")
		}
	}
}

func TestSandboxRetriesHonourRetryAfterAndBackOff(t *testing.T) {
	attempts := 0
	s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return tokenOK(""), nil
		}
		attempts++
		if attempts == 1 {
			return reply(429, "", "Retry-After", "3"), nil
		}
		if attempts == 2 {
			return reply(503, ""), nil
		}
		return reply(200, catalog(feature("x", "2022-06-01T10:00:00Z", squareFootprint), "")), nil
	}, SandboxOptions{})
	got, err := s.Search(context.Background(), searchQuery())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, []time.Duration{3 * time.Second, 1 * time.Second}, m.sleeps, "Retry-After first, then 0.5s * 2^attempt")
}

func TestSandboxLongRetryAfterIsSurfacedNotWaited(t *testing.T) {
	s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return tokenOK(""), nil
		}
		return reply(429, "", "Retry-After", "30"), nil
	}, SandboxOptions{})
	_, err := s.Search(context.Background(), searchQuery())
	perr := asPlanetError(t, err)
	assert.Equal(t, CodeUpstreamRateLimited, perr.Code)
	require.NotNil(t, perr.RetryAfter)
	assert.Equal(t, 30, *perr.RetryAfter)
	assert.Empty(t, m.sleeps)
	assert.Equal(t, 1, m.count(catalogPath))
}

func TestParseRetryAfter(t *testing.T) {
	intPtr := func(n int) *int { return &n }
	assert.Equal(t, intPtr(5), parseRetryAfter(" 5 "))
	assert.Equal(t, intPtr(86400), parseRetryAfter("999999"))
	assert.Equal(t, intPtr(0), parseRetryAfter("0"))
	for _, v := range []string{"", "soon", "-1", "1.5", "Wed, 21 Oct 2026 07:28:00 GMT"} {
		assert.Nil(t, parseRetryAfter(v), v)
	}
}

func TestSandboxRefreshesTheTokenOnceWhenDenied(t *testing.T) {
	tokens := 0
	s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			tokens++
			return reply(200, fmt.Sprintf(`{"access_token":"tok-%d","expires_in":3600}`, tokens)), nil
		}
		if r.Header.Get("Authorization") == "Bearer tok-1" {
			return reply(401, ""), nil // the first token has expired upstream
		}
		return reply(200, catalog(feature("x", "2022-06-01T10:00:00Z", squareFootprint), "")), nil
	}, SandboxOptions{})
	got, err := s.Search(context.Background(), searchQuery())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, 2, m.count(tokenPath))
	assert.Equal(t, 2, m.count(catalogPath))
}

func TestSandboxReusesAndRenewsTheToken(t *testing.T) {
	s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return reply(200, `{"access_token":"tok","expires_in":120}`), nil
		}
		return reply(200, catalog("", "")), nil
	}, SandboxOptions{})
	for range 3 {
		_, err := s.Search(context.Background(), searchQuery())
		require.NoError(t, err)
	}
	assert.Equal(t, 1, m.count(tokenPath))

	m.mu.Lock()
	m.now = m.now.Add(61 * time.Second) // expires_in 120 minus the 60 s safety margin
	m.mu.Unlock()
	_, err := s.Search(context.Background(), searchQuery())
	require.NoError(t, err)
	assert.Equal(t, 2, m.count(tokenPath))
}

func TestSandboxBadTokenAnswers(t *testing.T) {
	for name, resp := range map[string]*http.Response{
		"no token":  reply(200, `{"expires_in":60}`),
		"not json":  reply(200, `nope`),
		"denied":    reply(401, `{}`),
		"forbidden": reply(403, `{}`),
	} {
		s, _ := newSandbox(t, func(int, recorded) (*http.Response, error) { return resp, nil }, SandboxOptions{})
		_, err := s.Search(context.Background(), searchQuery())
		perr := asPlanetError(t, err)
		if resp.StatusCode == 200 {
			assert.Equal(t, CodeUpstreamUnavailable, perr.Code, name)
		} else {
			assert.Equal(t, CodeUpstreamDenied, perr.Code, name)
		}
	}
}

// pngOf builds a minimal PNG header of the given size (the adapter only reads the IHDR).
func pngOf(w, h uint32, extra int) []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	b.Write([]byte{0, 0, 0, 13})
	b.WriteString("IHDR")
	for _, v := range []uint32{w, h} {
		b.Write([]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
	}
	b.Write([]byte{8, 2, 0, 0, 0})
	b.Write(make([]byte, 4+extra))
	return b.Bytes()
}

func TestSandboxRender(t *testing.T) {
	var processBody map[string]any
	var processHeaders http.Header
	s, _ := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return tokenOK(""), nil
		}
		processHeaders = r.Header
		require.NoError(t, json.Unmarshal(r.Body, &processBody))
		return reply(200, string(pngOf(256, 256, 10))), nil
	}, SandboxOptions{})

	acquired := time.Date(2022, 9, 27, 17, 12, 0, 0, time.UTC)
	img, err := s.Render(context.Background(), RenderRequest{
		SiteName: "private", ItemID: "scene-x", AcquiredAt: acquired,
		Bounds: [4]float64{-93.305, 44.947, -93.295, 44.953}, Width: 256, Height: 256,
	})
	require.NoError(t, err)
	assert.Equal(t, 256, img.Width)
	assert.Equal(t, [4]float64{-93.305, 44.947, -93.295, 44.953}, img.Bounds)
	assert.Equal(t, []string{"scene-x"}, img.SourceItemIDs)

	assert.Equal(t, "image/png", processHeaders.Get("Accept"))
	assert.Equal(t, "Bearer "+testToken, processHeaders.Get("Authorization"))
	assert.NotContains(t, mustJSON(t, processBody), "private")

	input := processBody["input"].(map[string]any)
	bounds := input["bounds"].(map[string]any)
	assert.Equal(t, []any{-93.305, 44.947, -93.295, 44.953}, bounds["bbox"])
	assert.Equal(t, map[string]any{"crs": "http://www.opengis.net/def/crs/EPSG/0/4326"}, bounds["properties"])
	data := input["data"].([]any)[0].(map[string]any)
	assert.Equal(t, SandboxCollection, data["type"])
	assert.Equal(t, map[string]any{"timeRange": map[string]any{"from": "2022-09-27T17:11:59Z", "to": "2022-09-27T17:12:01Z"}}, data["dataFilter"])
	output := processBody["output"].(map[string]any)
	assert.EqualValues(t, 256, output["width"])
	assert.Contains(t, processBody["evalscript"], "//VERSION=3")
}

func TestSandboxRenderValidatesThePNG(t *testing.T) {
	cases := map[string][]byte{
		"not a png":      []byte("<html>not an image</html>"),
		"too short":      []byte("\x89PNG\r\n\x1a\n"),
		"wrong size":     pngOf(128, 128, 10),
		"over 5 MiB":     pngOf(256, 256, domain.MaxArtifactBytes),
		"empty":          nil,
		"wrong aspect":   pngOf(256, 100, 10),
		"huge dimension": pngOf(1<<31, 256, 10),
	}
	for name, body := range cases {
		s, _ := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
			if r.URL.Path == tokenPath {
				return tokenOK(""), nil
			}
			return reply(200, string(body)), nil
		}, SandboxOptions{})
		_, err := s.Render(context.Background(), RenderRequest{ItemID: "x", AcquiredAt: time.Now(), Width: 256, Height: 256})
		assert.Equal(t, CodeProcessingFailed, asPlanetError(t, err).Code, name)
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

var _ net.Error = timeoutError{}

func TestSandboxTransportFailures(t *testing.T) {
	cases := map[string]struct {
		err  error
		code FailureCode
	}{
		"timeout":        {&url.Error{Op: "Post", URL: "x", Err: timeoutError{}}, CodeUpstreamTimeout},
		"deadline":       {context.DeadlineExceeded, CodeUpstreamTimeout},
		"connection":     {errors.New("connection refused"), CodeUpstreamUnavailable},
		"reset":          {io.ErrUnexpectedEOF, CodeUpstreamUnavailable},
		"secret in text": {errors.New("dial https://x?client_secret=" + testSecret), CodeUpstreamUnavailable},
	}
	for name, tc := range cases {
		s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
			if r.URL.Path == tokenPath {
				return tokenOK(""), nil
			}
			return nil, tc.err
		}, SandboxOptions{})
		_, err := s.Search(context.Background(), searchQuery())
		assert.Equal(t, tc.code, asPlanetError(t, err).Code, name)
		assert.Equal(t, 3, m.count(catalogPath), name+": retried within bounds")
		assert.NotContains(t, err.Error(), testSecret, name)
		assert.NotContains(t, m.logs.String(), testSecret, name)
	}
}

func TestSandboxBodyReadFailureIsUnavailable(t *testing.T) {
	s, _ := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return tokenOK(""), nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(errReader{})}, nil
	}, SandboxOptions{})
	_, err := s.Search(context.Background(), searchQuery())
	assert.Equal(t, CodeUpstreamUnavailable, asPlanetError(t, err).Code)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestSandboxCancellationReachesTheRequestAndIsNotAProviderError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan context.Context, 1)
	s, m := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return tokenOK(""), nil
		}
		started <- r.Context
		<-r.Context.Done() // the in-flight request observes the cancellation
		return nil, r.Context.Err()
	}, SandboxOptions{})

	errCh := make(chan error, 1)
	go func() { _, err := s.Search(ctx, searchQuery()); errCh <- err }()
	reqCtx := <-started
	cancel()
	err := <-errCh
	require.ErrorIs(t, err, context.Canceled)
	var perr *Error
	assert.False(t, errors.As(err, &perr), "a canceled request is the caller's decision, not an upstream failure")
	assert.ErrorIs(t, reqCtx.Err(), context.Canceled)
	assert.Equal(t, 1, m.count(catalogPath), "no retry after cancellation")
}

func TestSandboxStopsRetryingWhenTheSleepIsCanceled(t *testing.T) {
	s, _ := newSandbox(t, func(_ int, r recorded) (*http.Response, error) {
		if r.URL.Path == tokenPath {
			return tokenOK(""), nil
		}
		return reply(503, ""), nil
	}, SandboxOptions{Sleep: func(context.Context, time.Duration) error { return context.Canceled }})
	_, err := s.Search(context.Background(), searchQuery())
	require.ErrorIs(t, err, context.Canceled)
}

// rewriteTransport sends every request to a local httptest server, keeping path and body.
type rewriteTransport struct{ target *url.URL }

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(clone)
}

func TestSandboxAgainstAnHTTPTestServer(t *testing.T) {
	var gotAuthorization string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			_, _ = w.Write([]byte(`{"access_token":"served-token","expires_in":600}`))
		case catalogPath:
			gotAuthorization = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/geo+json")
			_, _ = w.Write([]byte(catalog(feature("live-1", "2022-07-01T10:00:00Z", squareFootprint), "")))
		case processPath:
			time.Sleep(300 * time.Millisecond) // slower than the caller's deadline below
		case "/redirect-target":
			t.Error("the adapter must not follow redirects")
		}
	}))
	defer srv.Close()
	target, err := url.Parse(srv.URL)
	require.NoError(t, err)
	client := NewHTTPClient()
	client.Transport = rewriteTransport{target: target}
	s := NewSandbox(client, NewCredentials("id", "secret"), SandboxOptions{})

	got, err := s.Search(context.Background(), searchQuery())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "Bearer served-token", gotAuthorization)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = s.Render(ctx, RenderRequest{ItemID: "x", AcquiredAt: time.Now(), Width: 4, Height: 4})
	assert.Equal(t, CodeUpstreamTimeout, asPlanetError(t, err).Code, "a deadline is an upstream timeout")
}

func TestHTTPClientDoesNotFollowRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("redirect followed")
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	resp, err := NewHTTPClient().Get(redirector.URL) //nolint:noctx // test server on loopback
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusFound, resp.StatusCode)
}

func TestCredentialsNeverPrintOrLog(t *testing.T) {
	c := NewCredentials("the-id", testSecret)
	for _, text := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), c.String()} {
		assert.NotContains(t, text, testSecret)
		assert.NotContains(t, text, "the-id")
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "creds", c)
	assert.NotContains(t, buf.String(), testSecret)
	assert.Contains(t, buf.String(), "redacted")
}

func TestLoadCredentials(t *testing.T) {
	write := func(content string) string {
		path := t.TempDir() + "/creds.json"
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	c, err := LoadCredentials(write(`{"client_id":"a","client_secret":"b"}`))
	require.NoError(t, err)
	assert.Equal(t, "a", c.clientID)
	assert.Equal(t, "b", c.clientSecret)

	for _, bad := range []string{`{}`, `{"client_id":"a"}`, `{"client_id":"","client_secret":"b"}`, `nope`, `[]`, `{"client_id":1,"client_secret":2}`} {
		_, err := LoadCredentials(write(bad))
		require.ErrorIs(t, err, ErrCredentials, bad)
		assert.NotContains(t, err.Error(), "client_secret\":\"b", "the error never contains file content")
	}
	_, err = LoadCredentials(t.TempDir() + "/missing.json")
	require.ErrorIs(t, err, ErrCredentials)
}
