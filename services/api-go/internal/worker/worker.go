// Package worker runs the durable comparison jobs.
//
// Rules this package enforces (contracts/README.md, "Jobs are at-least-once with fenced leases"):
//   - No database transaction (and no pooled connection) is held while the provider is called.
//   - The lease is extended while work is in progress; losing it cancels the work.
//   - The result is published in ONE transaction: provenance, both artifacts, then completion, all
//     fenced by the lease token. Any fenced write that affects 0 rows rolls the whole publication back.
//   - Retryable provider failures return the job to the queue with a back-off until max_attempts;
//     every other failure ends the job at once. Failure messages are fixed safe strings.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/awelters/sitewatch/services/api-go/internal/db"
	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/storage"
)

// Outcome is what happened to one claimed job.
type Outcome string

// Job outcomes.
const (
	Succeeded      Outcome = "succeeded"
	RetryScheduled Outcome = "retry_scheduled"
	Failed         Outcome = "failed"
	LeaseLost      Outcome = "lease_lost"
	// Abandoned is infrastructure trouble: the lease expires and the job is reclaimed.
	Abandoned Outcome = "abandoned"
	// Requeued is a shutdown while working.
	Requeued Outcome = "requeued"
)

const (
	infrastructurePause = 5 * time.Second
	// dbCallLimit bounds the polling calls so a black-holed connection cannot stall the loop forever.
	dbCallLimit        = 30 * time.Second
	terminalWriteLimit = 10 * time.Second
)

// Settings tunes the worker. Zero RetryBackoff selects the mode default.
type Settings struct {
	Lease          time.Duration
	Heartbeat      time.Duration
	Poll           time.Duration
	Sweep          time.Duration
	ShutdownGrace  time.Duration
	RetryBackoff   time.Duration
	FakeMode       bool
	OrphanInterval time.Duration
	OrphanGrace    time.Duration
}

// Deps are the worker's collaborators. Clock is the single time source for claims, leases, retries
// and results.
type Deps struct {
	Pool     *pgxpool.Pool
	Provider planet.Provider
	Store    *storage.Store
	Clock    func() time.Time
	Log      *slog.Logger
	Settings Settings
}

// Worker claims and runs jobs.
type Worker struct {
	pool     *pgxpool.Pool
	q        *dbgen.Queries
	provider planet.Provider
	store    *storage.Store
	clock    func() time.Time
	log      *slog.Logger
	set      Settings
}

// New builds a worker.
func New(d Deps) *Worker {
	if d.Clock == nil {
		d.Clock = func() time.Time { return time.Now().UTC() }
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	return &Worker{pool: d.Pool, q: dbgen.New(d.Pool), provider: d.Provider, store: d.Store, clock: d.Clock, log: d.Log, set: d.Settings}
}

func (w *Worker) now() time.Time { return w.clock().UTC() }

// NewID is a worker label for lease_owner. It is only a label: fencing uses the lease token.
func NewID() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s:%d:%s", host, os.Getpid(), uuid.NewString()[:6])
}

// ClaimNext claims the next due job, or returns nil when there is none.
func (w *Worker) ClaimNext(ctx context.Context, workerID string) (*dbgen.ClaimNextJobRow, error) {
	now := w.now()
	expires := now.Add(w.set.Lease)
	row, err := w.q.ClaimNextJob(ctx, dbgen.ClaimNextJobParams{UpdatedAt: now, LeaseOwner: &workerID, LeaseExpiresAt: &expires})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil //nolint:nilnil // no due job is a normal outcome, not an error
	}
	if err != nil {
		return nil, fmt.Errorf("claim job: %w", err)
	}
	return &row, nil
}

// SweepExpired fails jobs whose lease expired on their final attempt; nothing else would ever claim them.
func (w *Worker) SweepExpired(ctx context.Context) (int64, error) {
	failed, err := w.q.FailExpiredExhaustedJobs(ctx, w.now())
	if err != nil {
		return 0, fmt.Errorf("sweep expired jobs: %w", err)
	}
	if failed > 0 {
		w.log.Warn("expired_exhausted_jobs_failed", "count", failed)
	}
	return failed, nil
}

// SweepOrphans deletes artifact files no row references and that are older than the grace period
// (a crash between writing a file and committing its row leaves such files).
func (w *Worker) SweepOrphans(ctx context.Context, grace time.Duration) (int, error) {
	keys, err := w.q.ListArtifactStorageKeys(ctx)
	if err != nil {
		return 0, fmt.Errorf("list artifact keys: %w", err)
	}
	referenced := make(map[string]bool, len(keys))
	for _, k := range keys {
		referenced[k] = true
	}
	files, err := w.store.List()
	if err != nil {
		return 0, fmt.Errorf("list stored files: %w", err)
	}
	deleted := 0
	cutoff := w.now().Add(-grace)
	for _, f := range files {
		if referenced[f.Key] || f.ModTime.After(cutoff) {
			continue
		}
		if err := w.store.Delete(f.Key); err != nil {
			w.log.Warn("orphan_delete_failed")
			continue
		}
		deleted++
	}
	if deleted > 0 {
		w.log.Info("orphan_artifacts_deleted", "count", deleted)
	}
	return deleted, nil
}

// SchemaVersion is the highest applied Goose version (0 when never migrated).
func (w *Worker) SchemaVersion(ctx context.Context) (int64, error) {
	version, err := w.q.GetSchemaVersion(ctx)
	if err != nil {
		if db.IsUndefinedTable(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// waitForSchema returns true once the database has the migration level this build needs, false if
// stopped first.
func (w *Worker) waitForSchema(ctx context.Context) bool {
	for ctx.Err() == nil {
		version, err := w.SchemaVersion(ctx)
		switch {
		case err != nil:
			w.log.Warn("database_not_ready", "error", err)
		case version >= domain.RequiredSchemaVersion:
			return true
		default:
			w.log.Warn("schema_too_old", "have", version, "need", domain.RequiredSchemaVersion)
		}
		sleep(ctx, infrastructurePause)
	}
	return false
}

// Run polls, claims, runs, sweeps and stops gracefully when ctx is canceled: the running job gets
// the shutdown grace period, then is canceled and re-queued immediately.
func (w *Worker) Run(ctx context.Context, workerID string) {
	w.log.Info("worker_started", "worker_id", workerID, "fake_mode", w.set.FakeMode)
	if !w.waitForSchema(ctx) {
		return
	}
	var nextSweep, nextOrphans time.Time
	for ctx.Err() == nil {
		if now := time.Now(); !now.Before(nextSweep) {
			sweepCtx, cancelSweep := context.WithTimeout(ctx, dbCallLimit)
			_, err := w.SweepExpired(sweepCtx)
			cancelSweep()
			if err != nil {
				w.log.Warn("sweep_failed", "error", err)
			}
			nextSweep = now.Add(w.set.Sweep)
		}
		if w.set.OrphanInterval > 0 && !time.Now().Before(nextOrphans) {
			if _, err := w.SweepOrphans(ctx, w.set.OrphanGrace); err != nil {
				w.log.Warn("orphan_sweep_failed", "error", err)
			}
			nextOrphans = time.Now().Add(w.set.OrphanInterval)
		}
		claimCtx, cancelClaim := context.WithTimeout(ctx, dbCallLimit)
		claim, err := w.ClaimNext(claimCtx, workerID)
		cancelClaim()
		if err != nil {
			w.log.Warn("claim_failed", "error", err)
			sleep(ctx, infrastructurePause)
			continue
		}
		if claim == nil {
			sleep(ctx, w.set.Poll)
			continue
		}
		w.runWithGrace(ctx, *claim)
	}
	w.log.Info("worker_stopped", "worker_id", workerID)
}

func (w *Worker) runWithGrace(ctx context.Context, claim dbgen.ClaimNextJobRow) {
	jobCtx, cancelJob := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelJob()
	done := make(chan Outcome, 1)
	go func() { done <- w.ProcessJob(jobCtx, claim) }()
	select {
	case <-done:
	case <-ctx.Done():
		w.log.Info("shutdown_waiting_for_job", "grace_seconds", w.set.ShutdownGrace.Seconds())
		timer := time.NewTimer(w.set.ShutdownGrace)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			cancelJob()
			<-done
		}
	}
}
