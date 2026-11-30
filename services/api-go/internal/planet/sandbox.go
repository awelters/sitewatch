package planet

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/awelters/sitewatch/services/api-go/internal/domain"
)

// Sandbox endpoints and provenance text. Behavior follows docs/notes.md (Planet Sandbox findings):
// the Sandbox collection exists only on the EU deployment; Catalog search needs
// `Accept: application/geo+json` and returns newest first with `context.next`; scene results carry
// NO cloud cover; renders need `Accept: image/png`.
const (
	SandboxHost        = "services.sentinel-hub.com"
	SandboxCollection  = "byoc-28eef896-9632-4546-a99e-cea34d74b21e"
	SandboxAttribution = "Contains Planet Sandbox Data, (c) Planet Labs PBC, licensed CC BY-NC 4.0 " +
		"(https://creativecommons.org/licenses/by-nc/4.0/). Modified: true-colour rendering, resampled." //nolint:misspell // the same provenance text as the Python adapter
	SandboxLicense = "CC-BY-NC-4.0"

	tokenPath   = "/auth/realms/main/protocol/openid-connect/token" //nolint:gosec // URL path, not a credential
	catalogPath = "/catalog/v1/search"
	processPath = "/process/v1"
	pageLimit   = 100
	maxJSONBody = 8 << 20

	trueColorEvalscript = "//VERSION=3\nfunction setup() {\n" +
		"  return { input: [\"red\", \"green\", \"blue\"], output: { bands: 3 } };\n}\n" +
		"function evaluatePixel(s) {\n" +
		"  return [2.5 * s.red / 10000, 2.5 * s.green / 10000, 2.5 * s.blue / 10000];\n}"
)

var (
	renderWindow = time.Second
	pngMagic     = []byte("\x89PNG\r\n\x1a\n")
)

// SandboxOptions tunes the adapter. Zero values select the defaults.
type SandboxOptions struct {
	RenderPixels  int           // default 256
	MaxPages      int           // catalog pages per search, default 10
	MaxRetries    int           // default 2
	MaxRetrySleep time.Duration // default 5s; a longer Retry-After is surfaced instead of waited
	Sleep         func(ctx context.Context, d time.Duration) error
	Now           func() time.Time
	Logger        *slog.Logger
}

// Sandbox is the Planet Sandbox adapter over the Sentinel Hub Catalog and Processing APIs. Credentials
// are only ever sent to the vendor host; response bodies are never logged or surfaced.
type Sandbox struct {
	client     *http.Client
	creds      Credentials
	base       string
	opts       SandboxOptions
	descriptor Descriptor

	mu           sync.Mutex
	token        string
	tokenExpires time.Time
}

// NewSandbox builds the adapter. The client should not follow redirects (see NewHTTPClient).
func NewSandbox(client *http.Client, creds Credentials, opts SandboxOptions) *Sandbox {
	if opts.RenderPixels == 0 {
		opts.RenderPixels = 256
	}
	if opts.MaxPages == 0 {
		opts.MaxPages = 10
	}
	if opts.MaxRetries == 0 {
		opts.MaxRetries = 2
	}
	if opts.MaxRetrySleep == 0 {
		opts.MaxRetrySleep = 5 * time.Second
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepContext
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Sandbox{
		client: client,
		creds:  creds,
		base:   "https://" + SandboxHost,
		opts:   opts,
		descriptor: Descriptor{
			Name:         "planet",
			Collection:   SandboxCollection,
			DataMode:     "planet_sandbox",
			Attribution:  SandboxAttribution,
			License:      SandboxLicense,
			Mosaicking:   "SIMPLE",
			RenderWidth:  opts.RenderPixels,
			RenderHeight: opts.RenderPixels,
		},
	}
}

// NewHTTPClient is the client for live mode: bounded timeouts and no redirects.
func NewHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	transport.MaxConnsPerHost = 4
	return &http.Client{
		Timeout:       30 * time.Second,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

// Descriptor implements Provider.
func (s *Sandbox) Descriptor() Descriptor { return s.descriptor }

func statusError(status int, retryAfter *int, rendering bool) *Error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return NewError(CodeUpstreamDenied)
	case status == http.StatusTooManyRequests:
		return &Error{Code: CodeUpstreamRateLimited, RetryAfter: retryAfter}
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return NewError(CodeUpstreamTimeout)
	case status >= 500:
		return NewError(CodeUpstreamUnavailable)
	case rendering:
		return NewError(CodeProcessingFailed)
	default:
		return NewError(CodeUpstreamUnavailable)
	}
}

// parseRetryAfter reads delta-seconds only; HTTP dates are ignored (the caller backs off itself).
func parseRetryAfter(value string) *int {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			return nil
		}
	}
	n, err := strconv.Atoi(value)
	if err != nil || n > 86400 {
		n = 86400
	}
	return &n
}

type request struct {
	url     string
	headers map[string]string
	body    []byte
}

func (s *Sandbox) do(ctx context.Context, r request) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(r.body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	return s.client.Do(req) //nolint:wrapcheck // classified by the caller
}

func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("request canceled: %w", ctx.Err())
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return NewError(CodeUpstreamTimeout)
	}
	return NewError(CodeUpstreamUnavailable)
}

// send is one POST with bounded retries for rate limits, timeouts and 5xx; it returns the 200 body.
func (s *Sandbox) send(ctx context.Context, r request, rendering bool, limit int64) ([]byte, error) {
	var last *Error
	for attempt := 0; attempt <= s.opts.MaxRetries; attempt++ {
		resp, err := s.do(ctx, r)
		switch {
		case err != nil:
			terr := transportError(ctx, err)
			var perr *Error
			if !errors.As(terr, &perr) {
				return nil, terr
			}
			last = perr
		default:
			status := resp.StatusCode
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			if status == http.StatusOK {
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
				_ = resp.Body.Close()
				if readErr != nil {
					last = transportErrorOrDefault(ctx, readErr)
					if ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled) {
						return nil, fmt.Errorf("request canceled: %w", ctx.Err())
					}
					break
				}
				if int64(len(body)) > limit {
					return nil, NewError(CodeProcessingFailed)
				}
				return body, nil
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			last = statusError(status, retryAfter, rendering)
			s.opts.Logger.Warn("planet_request_failed", "status", status, "path", requestPath(r.url))
		}
		if !last.Retryable() || attempt == s.opts.MaxRetries || ctx.Err() != nil {
			return nil, last
		}
		delay := 500 * time.Millisecond << attempt
		if last.RetryAfter != nil {
			delay = time.Duration(*last.RetryAfter) * time.Second
		}
		if delay > s.opts.MaxRetrySleep {
			return nil, last
		}
		if err := s.opts.Sleep(ctx, delay); err != nil {
			return nil, err
		}
	}
	return nil, last
}

func transportErrorOrDefault(ctx context.Context, err error) *Error {
	var perr *Error
	if errors.As(transportError(ctx, err), &perr) {
		return perr
	}
	return NewError(CodeUpstreamUnavailable)
}

func requestPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Path
}

func (s *Sandbox) bearer(ctx context.Context, force bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !force && s.token != "" && s.opts.Now().Before(s.tokenExpires) {
		return s.token, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {s.creds.clientID},
		"client_secret": {s.creds.clientSecret},
	}
	body, err := s.send(ctx, request{
		url: s.base + tokenPath,
		headers: map[string]string{
			"Accept":       "application/json",
			"Content-Type": "application/x-www-form-urlencoded",
		},
		body: []byte(form.Encode()),
	}, false, maxJSONBody)
	if err != nil {
		return "", err
	}
	var doc struct {
		AccessToken string   `json:"access_token"`
		ExpiresIn   *float64 `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.AccessToken == "" {
		return "", NewError(CodeUpstreamUnavailable)
	}
	lifetime := 300.0
	if doc.ExpiresIn != nil {
		lifetime = *doc.ExpiresIn
	}
	s.token = doc.AccessToken
	s.tokenExpires = s.opts.Now().Add(time.Duration(max(lifetime-60, 1) * float64(time.Second)))
	return s.token, nil
}

// call sends an authorized request; an expired token looks like a denial, so it refreshes once.
func (s *Sandbox) call(ctx context.Context, path, accept string, payload any, rendering bool, limit int64) ([]byte, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var lastErr error
	for _, reauthenticate := range []bool{false, true} {
		token, err := s.bearer(ctx, reauthenticate)
		if err != nil {
			return nil, err
		}
		body, err := s.send(ctx, request{
			url: s.base + path,
			headers: map[string]string{
				"Accept":        accept,
				"Content-Type":  "application/json",
				"Authorization": "Bearer " + token,
			},
			body: encoded,
		}, rendering, limit)
		if err == nil {
			return body, nil
		}
		lastErr = err
		var perr *Error
		if !errors.As(err, &perr) || perr.Code != CodeUpstreamDenied {
			return nil, err
		}
	}
	return nil, lastErr
}

// Search implements Provider.
func (s *Sandbox) Search(ctx context.Context, q SearchQuery) ([]SceneCandidate, error) {
	var geometry json.RawMessage
	if err := json.Unmarshal([]byte(q.GeometryGeoJSON), &geometry); err != nil {
		return nil, NewError(CodeProcessingFailed)
	}
	var found []SceneCandidate
	seen := map[string]bool{}
	var next json.RawMessage
	for range s.opts.MaxPages {
		body := map[string]any{
			"collections": []string{SandboxCollection},
			"intersects":  geometry,
			"datetime":    isoZ(q.Start) + "/" + isoZ(q.End),
			"limit":       pageLimit,
		}
		if next != nil {
			body["next"] = next
		}
		raw, err := s.call(ctx, catalogPath, "application/geo+json", body, false, maxJSONBody)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Features []json.RawMessage `json:"features"`
			Context  *struct {
				Next json.RawMessage `json:"next"`
			} `json:"context"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || doc.Features == nil {
			return nil, NewError(CodeUpstreamUnavailable)
		}
		for _, feature := range doc.Features {
			if c, ok := candidateFromFeature(feature); ok && !seen[c.ItemID] {
				seen[c.ItemID] = true
				found = append(found, c)
			}
		}
		next = nil
		if doc.Context != nil && len(doc.Context.Next) > 0 && string(doc.Context.Next) != "null" {
			next = doc.Context.Next
		}
		if next == nil {
			return found, nil
		}
	}
	return nil, ErrTooManyScenes
}

// candidateFromFeature reads a search result as a scene; features without an id, a time or a polygon
// are skipped.
func candidateFromFeature(raw json.RawMessage) (SceneCandidate, bool) {
	var f struct {
		ID         string `json:"id"`
		Properties struct {
			Datetime string `json:"datetime"`
		} `json:"properties"`
		Geometry struct {
			Type        string          `json:"type"`
			Coordinates json.RawMessage `json:"coordinates"`
		} `json:"geometry"`
	}
	if err := json.Unmarshal(raw, &f); err != nil || f.ID == "" {
		return SceneCandidate{}, false
	}
	acquired, err := time.Parse(time.RFC3339, f.Properties.Datetime)
	if err != nil {
		return SceneCandidate{}, false
	}
	var footprint string
	switch f.Geometry.Type {
	case "Polygon":
		footprint = `{"type":"MultiPolygon","coordinates":[` + compact(f.Geometry.Coordinates) + `]}`
	case "MultiPolygon":
		footprint = `{"type":"MultiPolygon","coordinates":` + compact(f.Geometry.Coordinates) + `}`
	default:
		return SceneCandidate{}, false
	}
	return SceneCandidate{
		ItemID:           truncateRunes(f.ID, 256),
		AcquiredAt:       acquired.UTC(),
		FootprintGeoJSON: footprint,
	}, true
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func isoZ(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// Render implements Provider.
func (s *Sandbox) Render(ctx context.Context, r RenderRequest) (RenderedImage, error) {
	west, south, east, north := r.Bounds[0], r.Bounds[1], r.Bounds[2], r.Bounds[3]
	body := map[string]any{
		"input": map[string]any{
			"bounds": map[string]any{
				"bbox":       []float64{west, south, east, north},
				"properties": map[string]string{"crs": "http://www.opengis.net/def/crs/EPSG/0/4326"},
			},
			"data": []map[string]any{{
				"type": SandboxCollection,
				"dataFilter": map[string]any{
					"timeRange": map[string]string{
						"from": isoZ(r.AcquiredAt.Add(-renderWindow)),
						"to":   isoZ(r.AcquiredAt.Add(renderWindow)),
					},
				},
			}},
		},
		"output": map[string]any{
			"width":     r.Width,
			"height":    r.Height,
			"responses": []map[string]any{{"identifier": "default", "format": map[string]string{"type": "image/png"}}},
		},
		"evalscript": trueColorEvalscript,
	}
	data, err := s.call(ctx, processPath, "image/png", body, true, domain.MaxArtifactBytes)
	if err != nil {
		return RenderedImage{}, err
	}
	if len(data) < 24 || !bytes.HasPrefix(data, pngMagic) {
		return RenderedImage{}, NewError(CodeProcessingFailed)
	}
	w, h := binary.BigEndian.Uint32(data[16:20]), binary.BigEndian.Uint32(data[20:24])
	if int(w) != r.Width || int(h) != r.Height {
		return RenderedImage{}, NewError(CodeProcessingFailed)
	}
	return RenderedImage{
		PNG:           data,
		Width:         r.Width,
		Height:        r.Height,
		Bounds:        r.Bounds,
		SourceItemIDs: []string{r.ItemID},
	}, nil
}
