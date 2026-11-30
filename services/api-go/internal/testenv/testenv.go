// Package testenv assembles a migrated PostGIS database, the fake provider, an artifact store, the
// service and a worker for integration tests. It is imported by test files only.
package testenv

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/dbtest"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/logging"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/service"
	"github.com/awelters/sitewatch/services/api-go/internal/storage"
	"github.com/awelters/sitewatch/services/api-go/internal/worker"
)

// Poly is a small valid site polygon that intersects every fixture scene.
const Poly = `{"type":"Polygon","coordinates":[[[-93.305,44.947],[-93.295,44.947],[-93.295,44.953],[-93.305,44.953],[-93.305,44.947]]]}`

// FarPoly intersects no fixture scene.
const FarPoly = `{"type":"Polygon","coordinates":[[[10,10],[10.01,10],[10.01,10.01],[10,10.01],[10,10]]]}`

// Clock is a controllable time source shared by the service and the worker.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock starts at the given instant.
func NewClock(start time.Time) *Clock { return &Clock{now: start} }

// Now implements the clock function both the service and the worker take.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves time forward.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Options customize an Env.
type Options struct {
	Provider       planet.Provider
	Clock          func() time.Time
	WorkerSettings *worker.Settings
	JobMaxAttempts int32
}

// Env is one isolated database plus everything built on it.
type Env struct {
	Pool     *pgxpool.Pool
	DBURL    string
	Store    *storage.Store
	StoreDir string
	Provider planet.Provider
	Service  *service.Service
	Worker   *worker.Worker
	Settings worker.Settings
	Clock    func() time.Time
	Logs     *SafeBuffer
}

// SafeBuffer is a concurrency-safe log sink.
type SafeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write implements io.Writer.
func (b *SafeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns everything logged so far.
func (b *SafeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// DefaultSettings are fast worker settings for tests.
func DefaultSettings() worker.Settings {
	return worker.Settings{
		Lease: 5 * time.Second, Heartbeat: time.Second, Poll: 20 * time.Millisecond, Sweep: 100 * time.Millisecond,
		ShutdownGrace: 2 * time.Second, RetryBackoff: 30 * time.Millisecond, FakeMode: true,
	}
}

// New builds an Env, skipping the test when no PostGIS server is configured.
func New(t *testing.T, opts Options) *Env {
	t.Helper()
	pool, dbURL := dbtest.New(t)
	storeDir := t.TempDir()
	store, err := storage.Open(storeDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })

	provider := opts.Provider
	if provider == nil {
		fake, err := planet.NewFake(dbtest.FixturesDir(t))
		require.NoError(t, err)
		provider = fake
	}
	clock := opts.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	settings := DefaultSettings()
	if opts.WorkerSettings != nil {
		settings = *opts.WorkerSettings
	}
	logs := &SafeBuffer{}
	log := logging.New(logs, "debug")
	maxAttempts := opts.JobMaxAttempts
	if maxAttempts == 0 {
		maxAttempts = 3
	}
	return &Env{
		Pool: pool, DBURL: dbURL, Store: store, StoreDir: storeDir, Provider: provider, Settings: settings, Clock: clock, Logs: logs,
		Service: service.New(pool, service.Options{
			Provider: provider, Store: store, Clock: clock, JobMaxAttempts: maxAttempts, Logger: log,
		}),
		Worker: worker.New(worker.Deps{
			Pool: pool, Provider: provider, Store: store, Clock: clock, Log: log, Settings: settings,
		}),
	}
}

// NewWorker builds another worker over the same database and store (a second process).
func (e *Env) NewWorker(settings *worker.Settings) *worker.Worker {
	s := e.Settings
	if settings != nil {
		s = *settings
	}
	return worker.New(worker.Deps{
		Pool: e.Pool, Provider: e.Provider, Store: e.Store, Clock: e.Clock, Log: logging.New(e.Logs, "debug"), Settings: s,
	})
}

// CreateSite creates a site from GeoJSON text.
func (e *Env) CreateSite(t *testing.T, name, geometry string) apigen.Site {
	t.Helper()
	site, err := e.Service.CreateSite(context.Background(), service.SiteInput{Name: name, Geometry: json.RawMessage(geometry)})
	require.NoError(t, err)
	return site
}

// FullSearch searches the fixture interval (all six scenes) for a site.
func (e *Env) FullSearch(t *testing.T, siteID uuid.UUID) []apigen.Scene {
	t.Helper()
	result, err := e.Service.SearchScenes(context.Background(), service.SearchInput{
		SiteID: siteID,
		Start:  time.Date(2022, 5, 1, 0, 0, 0, 0, time.UTC),
		End:    time.Date(2022, 10, 31, 23, 59, 59, 0, time.UTC),
	})
	require.NoError(t, err)
	return result.Items
}

// Compare requests a comparison between two scenes.
func (e *Env) Compare(t *testing.T, siteID, before, after uuid.UUID, key string) apigen.JobAccepted {
	t.Helper()
	out, err := e.Service.CreateComparison(context.Background(), service.ComparisonInput{
		Key: key, SiteID: siteID, BeforeID: before, AfterID: after,
	})
	require.NoError(t, err)
	return out
}

// Queued creates a site named `name`, searches, and requests the comparison of the first and last
// scene: a queued job ready to be claimed.
func (e *Env) Queued(t *testing.T, name string) apigen.JobAccepted {
	t.Helper()
	site := e.CreateSite(t, name, Poly)
	scenes := e.FullSearch(t, site.Id)
	require.Len(t, scenes, 6)
	return e.Compare(t, site.Id, scenes[0].Id, scenes[5].Id, "key-"+uuid.NewString())
}

// Job reads a job through the service.
func (e *Env) Job(t *testing.T, id uuid.UUID) apigen.Job {
	t.Helper()
	job, err := e.Service.GetJob(context.Background(), id)
	require.NoError(t, err)
	return job
}

// RunNext claims the next due job and processes it; it reports the outcome, or "" when none was due.
func (e *Env) RunNext(t *testing.T) worker.Outcome {
	t.Helper()
	claim, err := e.Worker.ClaimNext(context.Background(), "test-worker")
	require.NoError(t, err)
	if claim == nil {
		return ""
	}
	return e.Worker.ProcessJob(context.Background(), *claim)
}
