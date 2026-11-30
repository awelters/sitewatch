package planet

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var fixturesDir = filepath.Join("..", "..", "..", "..", "fixtures", "planet")

func newFake(t *testing.T) *Fake {
	t.Helper()
	f, err := NewFake(fixturesDir)
	require.NoError(t, err)
	return f
}

var (
	fullStart = time.Date(2022, 5, 1, 0, 0, 0, 0, time.UTC)
	fullEnd   = time.Date(2022, 10, 31, 23, 59, 59, 0, time.UTC)
)

func TestFakeDescriptor(t *testing.T) {
	d := newFake(t).Descriptor()
	assert.Equal(t, "synthetic", d.Name)
	assert.Equal(t, "synthetic-demo", d.Collection)
	assert.Equal(t, "synthetic_demo", d.DataMode)
	assert.Equal(t, "CC0-1.0", d.License)
	assert.Empty(t, d.Mosaicking)
	assert.Equal(t, 128, d.RenderWidth)
	assert.Contains(t, d.Attribution, "Not satellite imagery")
}

func TestFakeSearchReturnsTheSixScenesInTheInterval(t *testing.T) {
	f := newFake(t)
	got, err := f.Search(context.Background(), SearchQuery{SiteName: "plain", Start: fullStart, End: fullEnd})
	require.NoError(t, err)
	require.Len(t, got, 6)

	ids := make([]string, len(got))
	for i, c := range got {
		ids[i] = c.ItemID
		assert.JSONEq(t, `{"type":"MultiPolygon","coordinates":[[[[-93.31,44.94],[-93.29,44.94],[-93.29,44.96],[-93.31,44.96],[-93.31,44.94]]]]}`, c.FootprintGeoJSON)
	}
	assert.Equal(t, []string{
		"synthetic-scene-0001", "synthetic-scene-0002", "synthetic-scene-0003",
		"synthetic-scene-0004", "synthetic-scene-0005", "synthetic-scene-0006",
	}, ids)

	// Cloud cover keeps its meaning: unknown is nil, a real 0 stays 0.
	assert.Nil(t, got[1].CloudCover)
	require.NotNil(t, got[3].CloudCover)
	assert.Equal(t, 0.0, *got[3].CloudCover)
	assert.Equal(t, 62.5, *got[2].CloudCover)
}

func TestFakeSearchIntervalIsInclusiveAndEmptyWhenNothingMatches(t *testing.T) {
	f := newFake(t)
	exact := time.Date(2022, 6, 14, 17, 10, 0, 0, time.UTC)
	got, err := f.Search(context.Background(), SearchQuery{SiteName: "x", Start: exact, End: exact})
	require.NoError(t, err)
	require.Len(t, got, 1)

	got, err = f.Search(context.Background(), SearchQuery{SiteName: "x", Start: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2030, 2, 1, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	assert.NotNil(t, got)
	assert.Empty(t, got)
}

func TestFakeSearchTriggers(t *testing.T) {
	f := newFake(t)
	cases := map[string]struct {
		code       FailureCode
		retryAfter int
	}{
		"fake-outcome:access-denied": {code: CodeUpstreamDenied},
		"fake-outcome:rate-limited":  {code: CodeUpstreamRateLimited, retryAfter: 2},
		"fake-outcome:timeout":       {code: CodeUpstreamTimeout},
	}
	for name, want := range cases {
		_, err := f.Search(context.Background(), SearchQuery{SiteName: name, Start: fullStart, End: fullEnd})
		var perr *Error
		require.ErrorAs(t, err, &perr, name)
		assert.Equal(t, want.code, perr.Code, name)
		if want.retryAfter > 0 {
			require.NotNil(t, perr.RetryAfter)
			assert.Equal(t, want.retryAfter, *perr.RetryAfter)
		} else {
			assert.Nil(t, perr.RetryAfter)
		}
	}

	got, err := f.Search(context.Background(), SearchQuery{SiteName: "fake-outcome:empty-results", Start: fullStart, End: fullEnd})
	require.NoError(t, err)
	assert.Empty(t, got)

	// Names are matched exactly: near misses behave normally, and render triggers do not affect search.
	for _, name := range []string{"Fake-Outcome:timeout", "fake-outcome:timeout ", "fake-outcome:render-timeout", "fake-outcome:unknown", "my fake-outcome:timeout"} {
		got, err := f.Search(context.Background(), SearchQuery{SiteName: name, Start: fullStart, End: fullEnd})
		require.NoError(t, err, name)
		assert.Len(t, got, 6, name)
	}
}

func TestFakeRender(t *testing.T) {
	f := newFake(t)
	img, err := f.Render(context.Background(), RenderRequest{SiteName: "plain", ItemID: "synthetic-scene-0002", Width: 128, Height: 128})
	require.NoError(t, err)
	assert.Equal(t, 128, img.Width)
	assert.Equal(t, 128, img.Height)
	assert.Equal(t, [4]float64{-93.305, 44.947, -93.295, 44.953}, img.Bounds)
	assert.Equal(t, []string{"synthetic-scene-0002"}, img.SourceItemIDs)
	assert.True(t, len(img.PNG) > 100 && string(img.PNG[1:4]) == "PNG")

	_, err = f.Render(context.Background(), RenderRequest{SiteName: "plain", ItemID: "no-such-scene"})
	var perr *Error
	require.ErrorAs(t, err, &perr)
	assert.Equal(t, CodeNoImagery, perr.Code)
	assert.False(t, perr.Retryable())
}

func TestFakeRenderTriggers(t *testing.T) {
	f := newFake(t)
	cases := map[string]struct {
		code      FailureCode
		retryable bool
	}{
		"fake-outcome:processing-failed":   {CodeProcessingFailed, false},
		"fake-outcome:render-denied":       {CodeUpstreamDenied, false},
		"fake-outcome:render-timeout":      {CodeUpstreamTimeout, true},
		"fake-outcome:render-rate-limited": {CodeUpstreamRateLimited, true},
	}
	for name, want := range cases {
		_, err := f.Render(context.Background(), RenderRequest{SiteName: name, ItemID: "synthetic-scene-0001"})
		var perr *Error
		require.ErrorAs(t, err, &perr, name)
		assert.Equal(t, want.code, perr.Code, name)
		assert.Equal(t, want.retryable, perr.Retryable(), name)
		assert.Equal(t, SafeMessage(want.code), perr.Message())
	}
}

func TestFakeHonoursCancellation(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.Search(ctx, SearchQuery{SiteName: "x", Start: fullStart, End: fullEnd})
	require.ErrorIs(t, err, context.Canceled)
	_, err = f.Render(ctx, RenderRequest{ItemID: "synthetic-scene-0001"})
	require.ErrorIs(t, err, context.Canceled)
}

func copyFixtures(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	require.NoError(t, os.CopyFS(dst, os.DirFS(fixturesDir)))
	return dst
}

func TestFakeRefusesFixturesThatDoNotMatchTheManifest(t *testing.T) {
	dir := copyFixtures(t)
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	require.NoError(t, err)
	tampered := strings.Replace(string(manifest), "66de4774", "00000000", 1)
	require.NotEqual(t, string(manifest), tampered)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(tampered), 0o600))
	_, err = NewFake(dir)
	require.ErrorIs(t, err, ErrFixtures)
}
func TestFakeRefusesMissingOrCorruptFixtures(t *testing.T) {
	_, err := NewFake(filepath.Join(t.TempDir(), "missing"))
	require.ErrorIs(t, err, ErrFixtures)

	dir := copyFixtures(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "images", "scene-0001.png"), []byte("not a png"), 0o600))
	_, err = NewFake(dir)
	require.ErrorIs(t, err, ErrFixtures)

	dir = copyFixtures(t)
	require.NoError(t, os.Remove(filepath.Join(dir, "images", "scene-0003.png")))
	_, err = NewFake(dir)
	require.ErrorIs(t, err, ErrFixtures)
}

func TestResolveFixturesDir(t *testing.T) {
	assert.Equal(t, "/explicit", ResolveFixturesDir("/explicit"))

	// From inside the repository the checkout's fixtures are found by walking up.
	found := ResolveFixturesDir("")
	abs, err := filepath.Abs(fixturesDir)
	require.NoError(t, err)
	assert.Equal(t, abs, found)

	t.Chdir(t.TempDir())
	exe, err := os.Executable()
	require.NoError(t, err)
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(exe), "fixtures", "planet", "scenes.json")); statErr != nil {
		got := ResolveFixturesDir("")
		// Neither the working directory nor the test binary's tree has fixtures: the container path.
		if got != ContainerFixturesDir {
			t.Skipf("test binary sits inside a tree with fixtures: %s", got)
		}
		assert.Equal(t, ContainerFixturesDir, got)
	}
}

func TestErrorRetryability(t *testing.T) {
	for _, code := range []FailureCode{CodeUpstreamTimeout, CodeUpstreamRateLimited, CodeUpstreamUnavailable} {
		assert.True(t, NewError(code).Retryable(), code)
	}
	for _, code := range []FailureCode{CodeUpstreamDenied, CodeNoImagery, CodeProcessingFailed, CodeArtifactFailed, CodeInternalError} {
		assert.False(t, NewError(code).Retryable(), code)
		assert.NotEmpty(t, SafeMessage(code), code)
	}
}
