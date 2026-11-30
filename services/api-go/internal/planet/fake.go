package planet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Fake-mode outcome triggers: the exact site name `fake-outcome:<id>` (contracts/README.md).
const triggerPrefix = "fake-outcome:"

type trigger struct {
	code       FailureCode
	retryAfter *int
}

func retrySeconds(n int) *int { return &n }

var (
	searchTriggers = map[string]trigger{
		"access-denied": {code: CodeUpstreamDenied},
		"rate-limited":  {code: CodeUpstreamRateLimited, retryAfter: retrySeconds(2)},
		"timeout":       {code: CodeUpstreamTimeout},
	}
	renderTriggers = map[string]trigger{
		"processing-failed":   {code: CodeProcessingFailed},
		"render-denied":       {code: CodeUpstreamDenied},
		"render-timeout":      {code: CodeUpstreamTimeout},
		"render-rate-limited": {code: CodeUpstreamRateLimited},
	}
)

// ErrFixtures reports unusable fake-provider fixtures.
var ErrFixtures = errors.New("fake provider fixtures are unusable")

type fakeScene struct {
	candidate SceneCandidate
	png       []byte
}

// Fake is the deterministic offline provider driven by fixtures/planet. Spatial filtering (the
// footprint intersects the site) is done by the service with the database's SceneRefIntersectsSite
// query, so this type only applies the interval.
type Fake struct {
	descriptor Descriptor
	bounds     [4]float64
	scenes     []fakeScene
	byID       map[string]int
}

type sceneFixture struct {
	ID         string          `json:"id"`
	AcquiredAt time.Time       `json:"acquired_at"`
	Cloud      *json.Number    `json:"cloud_cover_percent"`
	Footprint  json.RawMessage `json:"footprint"`
	Image      string          `json:"image"`
}

// NewFake loads the scenes, verifies every PNG against manifest.json and returns the provider.
func NewFake(dir string) (*Fake, error) {
	var doc struct {
		Provider    string         `json:"provider"`
		Collection  string         `json:"collection"`
		Attribution string         `json:"attribution"`
		Bounds      [4]float64     `json:"image_bounds_wgs84"`
		Scenes      []sceneFixture `json:"scenes"`
	}
	if err := readJSON(filepath.Join(dir, "scenes.json"), &doc); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrFixtures, dir)
	}
	var manifest struct {
		Images []struct {
			Image       string `json:"image"`
			PixelSHA256 string `json:"pixel_sha256"`
		} `json:"images"`
	}
	if err := readJSON(filepath.Join(dir, "manifest.json"), &manifest); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrFixtures, dir)
	}
	hashes := make(map[string]string, len(manifest.Images))
	for _, m := range manifest.Images {
		hashes[m.Image] = m.PixelSHA256
	}
	f := &Fake{
		descriptor: Descriptor{
			Name:         doc.Provider,
			Collection:   doc.Collection,
			DataMode:     "synthetic_demo",
			Attribution:  doc.Attribution,
			License:      "CC0-1.0",
			RenderWidth:  128,
			RenderHeight: 128,
		},
		bounds: doc.Bounds,
		byID:   make(map[string]int, len(doc.Scenes)),
	}
	for _, s := range doc.Scenes {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(s.Image))) //nolint:gosec // fixture path under the configured directory
		if err != nil {
			return nil, fmt.Errorf("%w: %s unreadable", ErrFixtures, s.Image)
		}
		if err := verifyFixturePNG(data, hashes[s.Image]); err != nil {
			return nil, fmt.Errorf("%w: %s does not match manifest.json: %w", ErrFixtures, s.Image, err)
		}
		footprint, err := multiPolygonText(s.Footprint)
		if err != nil {
			return nil, fmt.Errorf("%w: footprint of %s", ErrFixtures, s.ID)
		}
		c := SceneCandidate{
			ItemID:           s.ID,
			AcquiredAt:       s.AcquiredAt.UTC(),
			FootprintGeoJSON: footprint,
			Metadata:         map[string]any{"fixture": s.Image},
		}
		if s.Cloud != nil {
			v, err := s.Cloud.Float64()
			if err != nil {
				return nil, fmt.Errorf("%w: cloud cover of %s", ErrFixtures, s.ID)
			}
			c.CloudCover = &v
		}
		f.byID[s.ID] = len(f.scenes)
		f.scenes = append(f.scenes, fakeScene{candidate: c, png: data})
	}
	return f, nil
}

func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path) //nolint:gosec // fixture path under the configured directory
	if err != nil {
		return err //nolint:wrapcheck // caller replaces the message
	}
	return json.Unmarshal(raw, v) //nolint:wrapcheck // caller replaces the message
}

func multiPolygonText(raw json.RawMessage) (string, error) {
	var g struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return "", fmt.Errorf("decode footprint: %w", err)
	}
	switch g.Type {
	case "Polygon":
		return fmt.Sprintf(`{"type":"MultiPolygon","coordinates":[%s]}`, compact(g.Coordinates)), nil
	case "MultiPolygon":
		return fmt.Sprintf(`{"type":"MultiPolygon","coordinates":%s}`, compact(g.Coordinates)), nil
	default:
		return "", fmt.Errorf("unsupported footprint type %q", g.Type)
	}
}

func compact(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

// verifyFixturePNG checks the size and the SHA-256 of the raw RGB pixels against the manifest.
func verifyFixturePNG(data []byte, want string) error {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("decode png: %w", err)
	}
	b := img.Bounds()
	if b.Dx() != 128 || b.Dy() != 128 {
		return fmt.Errorf("image is %dx%d, not 128x128", b.Dx(), b.Dy())
	}
	h := sha256.New()
	row := make([]byte, 0, b.Dx()*3)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		row = row[:0]
		for x := b.Min.X; x < b.Max.X; x++ {
			row = append(row, rgb8(img, x, y)...)
		}
		_, _ = h.Write(row)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return errors.New("pixel hash differs")
	}
	return nil
}

func rgb8(img image.Image, x, y int) []byte {
	r, g, b, _ := img.At(x, y).RGBA()
	return []byte{byte(r >> 8), byte(g >> 8), byte(b >> 8)} //nolint:gosec // 16-bit channel values shifted right by 8 fit a byte
}

// Descriptor implements Provider.
func (f *Fake) Descriptor() Descriptor { return f.descriptor }

func siteTrigger(name string) (string, bool) {
	return strings.CutPrefix(name, triggerPrefix)
}

// Search implements Provider.
func (f *Fake) Search(ctx context.Context, q SearchQuery) ([]SceneCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	if id, ok := siteTrigger(q.SiteName); ok {
		if t, found := searchTriggers[id]; found {
			return nil, &Error{Code: t.code, RetryAfter: t.retryAfter}
		}
		if id == "empty-results" {
			return []SceneCandidate{}, nil
		}
	}
	out := make([]SceneCandidate, 0, len(f.scenes))
	for _, s := range f.scenes {
		at := s.candidate.AcquiredAt
		if !at.Before(q.Start) && !at.After(q.End) {
			out = append(out, s.candidate)
		}
	}
	return out, nil
}

// Render implements Provider.
func (f *Fake) Render(ctx context.Context, r RenderRequest) (RenderedImage, error) {
	if err := ctx.Err(); err != nil {
		return RenderedImage{}, fmt.Errorf("render: %w", err)
	}
	if id, ok := siteTrigger(r.SiteName); ok {
		if t, found := renderTriggers[id]; found {
			return RenderedImage{}, &Error{Code: t.code, RetryAfter: t.retryAfter}
		}
	}
	idx, ok := f.byID[r.ItemID]
	if !ok {
		return RenderedImage{}, NewError(CodeNoImagery)
	}
	return RenderedImage{
		PNG:           f.scenes[idx].png,
		Width:         128,
		Height:        128,
		Bounds:        f.bounds,
		SourceItemIDs: []string{r.ItemID},
	}, nil
}
