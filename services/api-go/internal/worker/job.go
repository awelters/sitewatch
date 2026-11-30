package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/awelters/sitewatch/services/api-go/internal/db"
	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/storage"
)

// errLeaseLost means another claim superseded this one (or its lease expired); the work is dropped.
var errLeaseLost = errors.New("lease lost")

type roleScene struct {
	role  string
	scene dbgen.GetSceneRefRow
}

type jobWork struct {
	comparisonID uuid.UUID
	siteName     string
	bounds       [4]float64
	provenance   apigen.Provenance
	scenes       [2]roleScene // before, after
}

// detached returns a context that survives the job's cancellation, for the terminal writes that
// must still reach the database during shutdown.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), terminalWriteLimit)
}

func token(claim dbgen.ClaimNextJobRow) (uuid.UUID, error) {
	if claim.LeaseToken == nil {
		return uuid.Nil, errors.New("a claimed job always carries a lease token")
	}
	return *claim.LeaseToken, nil
}

func (w *Worker) backoff(attempt int32, retryAfter *int) time.Duration {
	base := w.set.RetryBackoff
	if base == 0 {
		if w.set.FakeMode {
			base = time.Second
		} else {
			base = min(5*time.Second<<max(attempt-1, 0), 120*time.Second)
		}
	}
	if retryAfter != nil {
		base = max(base, time.Duration(*retryAfter)*time.Second)
	}
	return base
}

func (w *Worker) load(ctx context.Context, claim dbgen.ClaimNextJobRow) (jobWork, error) {
	comparison, err := w.q.GetComparison(ctx, claim.ComparisonID)
	if err != nil {
		return jobWork{}, fmt.Errorf("load comparison: %w", err)
	}
	site, err := w.q.GetSite(ctx, comparison.SiteID)
	if err != nil {
		return jobWork{}, fmt.Errorf("load site: %w", err)
	}
	before, err := w.q.GetSceneRef(ctx, comparison.BeforeSceneID)
	if err != nil {
		return jobWork{}, fmt.Errorf("load before scene: %w", err)
	}
	after, err := w.q.GetSceneRef(ctx, comparison.AfterSceneID)
	if err != nil {
		return jobWork{}, fmt.Errorf("load after scene: %w", err)
	}
	west, south, east, north, err := domain.BoundingBox(site.GeometryGeojson)
	if err != nil {
		return jobWork{}, fmt.Errorf("site bounds: %w", err)
	}
	var provenance apigen.Provenance
	if err := json.Unmarshal(comparison.Provenance, &provenance); err != nil {
		return jobWork{}, fmt.Errorf("decode provenance: %w", err)
	}
	return jobWork{
		comparisonID: comparison.ID,
		siteName:     site.Name,
		bounds:       [4]float64{west, south, east, north},
		provenance:   provenance,
		scenes:       [2]roleScene{{"before", before}, {"after", after}},
	}, nil
}

func hashHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// publish writes provenance, both artifacts and the completion in ONE transaction. A fenced write
// that affects no row means the lease is gone: the whole publication rolls back.
func (w *Worker) publish(ctx context.Context, claim dbgen.ClaimNextJobRow, work jobWork, images [2]planet.RenderedImage, keys [2]string) error {
	leaseToken, err := token(claim)
	if err != nil {
		return err
	}
	now := w.now()
	var sources []string
	seen := map[string]bool{}
	for _, img := range images {
		for _, id := range img.SourceItemIDs {
			if !seen[id] {
				seen[id] = true
				sources = append(sources, id)
			}
		}
	}
	provenance := work.provenance
	provenance.SourceItemIds = sources
	provenance.RenderedAt = &now
	provenanceJSON, err := json.Marshal(provenance)
	if err != nil {
		return fmt.Errorf("encode provenance: %w", err)
	}

	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin publication: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := detached(ctx)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	q := w.q.WithTx(tx)
	updated, err := q.UpdateComparisonProvenance(ctx, dbgen.UpdateComparisonProvenanceParams{
		Provenance: provenanceJSON, ComparisonID: work.comparisonID, LeaseToken: leaseToken, Now: now,
	})
	if err != nil {
		return fmt.Errorf("update provenance: %w", err)
	}
	if updated == 0 {
		return errLeaseLost
	}
	for i, rs := range work.scenes {
		img := images[i]
		_, err := q.UpsertArtifact(ctx, dbgen.UpsertArtifactParams{
			ComparisonID: work.comparisonID, Role: rs.role, StorageKey: keys[i], Sha256: hashHex(img.PNG),
			MediaType: "image/png", ByteSize: int32(len(img.PNG)), //nolint:gosec // capped at 5 MiB by the store
			Width: int32(img.Width), Height: int32(img.Height), //nolint:gosec // render sizes are bounded
			BoundWest: img.Bounds[0], BoundSouth: img.Bounds[1], BoundEast: img.Bounds[2], BoundNorth: img.Bounds[3],
			AcquiredAt: rs.scene.AcquiredAt, LeaseToken: leaseToken, Now: now,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errLeaseLost
		}
		if err != nil {
			return fmt.Errorf("upsert %s artifact: %w", rs.role, err)
		}
	}
	completed, err := q.CompleteJobSucceeded(ctx, dbgen.CompleteJobSucceededParams{UpdatedAt: now, ID: claim.ID, LeaseToken: &leaseToken})
	if err != nil {
		return fmt.Errorf("complete job: %w", err)
	}
	if completed == 0 {
		return errLeaseLost
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit publication: %w", err)
	}
	return nil
}

func (w *Worker) renderAndPublish(ctx context.Context, claim dbgen.ClaimNextJobRow, written *[]string) error {
	work, err := w.load(ctx, claim)
	if err != nil {
		return err
	}
	descriptor := w.provider.Descriptor()
	var images [2]planet.RenderedImage
	for i, rs := range work.scenes {
		images[i], err = w.provider.Render(ctx, planet.RenderRequest{
			SiteName: work.siteName, ItemID: rs.scene.ItemID, AcquiredAt: rs.scene.AcquiredAt.UTC(),
			Bounds: work.bounds, Width: descriptor.RenderWidth, Height: descriptor.RenderHeight,
		})
		if err != nil {
			return fmt.Errorf("render %s: %w", rs.role, err)
		}
	}
	var keys [2]string
	for i, rs := range work.scenes {
		keys[i] = storage.Key(work.comparisonID, claim.Attempts, rs.role)
		if err := w.store.Put(keys[i], images[i].PNG); err != nil {
			return fmt.Errorf("store %s artifact: %w", rs.role, err)
		}
		*written = append(*written, keys[i])
	}
	return w.publish(ctx, claim, work, images, keys)
}

func (w *Worker) heartbeat(ctx context.Context, claim dbgen.ClaimNextJobRow, lost func()) {
	leaseToken, err := token(claim)
	if err != nil {
		return
	}
	ticker := time.NewTicker(w.set.Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now := w.now()
		expires := now.Add(w.set.Lease)
		extended, err := w.q.ExtendJobLease(ctx, dbgen.ExtendJobLeaseParams{
			UpdatedAt: now, ID: claim.ID, LeaseExpiresAt: &expires, LeaseToken: &leaseToken,
		})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			w.log.Warn("lease_extension_failed", "error", err)
			continue
		}
		if extended == 0 {
			lost()
			return
		}
	}
}

// withLease runs work while a heartbeat keeps extending the lease. Losing the lease cancels the work.
func (w *Worker) withLease(ctx context.Context, claim dbgen.ClaimNextJobRow, work func(context.Context) error) error {
	workCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		w.heartbeat(workCtx, claim, func() { cancel(errLeaseLost) })
	}()
	err := work(workCtx)
	lost := errors.Is(context.Cause(workCtx), errLeaseLost)
	cancel(nil)
	<-heartbeatDone
	if err != nil && lost {
		return errLeaseLost
	}
	return err
}

func (w *Worker) cleanup(written []string) {
	for _, key := range written {
		if err := w.store.Delete(key); err != nil {
			w.log.Warn("artifact_cleanup_failed")
		}
	}
}

// finish records a provider failure: back to the queue with a back-off while attempts remain and the
// failure is retryable, otherwise failed at once. A fenced write that affects no row is a lost lease.
func (w *Worker) finish(ctx context.Context, claim dbgen.ClaimNextJobRow, perr *planet.Error) Outcome {
	leaseToken, err := token(claim)
	if err != nil {
		w.log.Error("job_without_token", "error", err)
		return Abandoned
	}
	dctx, cancel := detached(ctx)
	defer cancel()
	now := w.now()
	var changed int64
	outcome := Failed
	if perr.Retryable() && claim.Attempts < claim.MaxAttempts {
		delay := w.backoff(claim.Attempts, perr.RetryAfter)
		changed, err = w.q.ScheduleJobRetry(dctx, dbgen.ScheduleJobRetryParams{
			UpdatedAt: now, ID: claim.ID, RunAfter: now.Add(delay), LeaseToken: &leaseToken,
		})
		outcome = RetryScheduled
	} else {
		code, message, retryable := string(perr.Code), perr.Message(), perr.Retryable()
		changed, err = w.q.FailJob(dctx, dbgen.FailJobParams{
			UpdatedAt: now, ID: claim.ID, FailureCode: &code, FailureMessage: &message,
			FailureRetryable: &retryable, LeaseToken: &leaseToken,
		})
	}
	if err != nil {
		w.log.Warn("job_outcome_not_recorded", "error", err)
		return Abandoned
	}
	if changed == 0 {
		w.log.Warn("lease_lost_before_outcome", "code", string(perr.Code))
		return LeaseLost
	}
	w.log.Info("job_outcome", "job_id", claim.ID.String(), "outcome", string(outcome),
		"failure_code", string(perr.Code), "attempt", claim.Attempts)
	return outcome
}

// requeueForShutdown returns interrupted work to the queue now instead of waiting for the lease.
func (w *Worker) requeueForShutdown(ctx context.Context, claim dbgen.ClaimNextJobRow) {
	if claim.Attempts >= claim.MaxAttempts {
		return // the periodic sweep fails it once the lease expires
	}
	leaseToken, err := token(claim)
	if err != nil {
		return
	}
	dctx, cancel := detached(ctx)
	defer cancel()
	now := w.now()
	if _, err := w.q.ScheduleJobRetry(dctx, dbgen.ScheduleJobRetryParams{
		UpdatedAt: now, ID: claim.ID, RunAfter: now, LeaseToken: &leaseToken,
	}); err != nil {
		w.log.Warn("requeue_on_shutdown_failed", "error", err)
	}
}

// ProcessJob runs a claimed job to an outcome; it never leaves the database mid-transaction.
func (w *Worker) ProcessJob(ctx context.Context, claim dbgen.ClaimNextJobRow) Outcome {
	log := w.log.With("job_id", claim.ID.String(), "attempt", claim.Attempts)
	var written []string
	log.Info("job_started", "comparison_id", claim.ComparisonID.String())
	err := w.withLease(ctx, claim, func(workCtx context.Context) error {
		return w.renderAndPublish(workCtx, claim, &written)
	})
	if err == nil {
		log.Info("job_outcome", "outcome", string(Succeeded))
		return Succeeded
	}
	w.cleanup(written)
	var perr *planet.Error
	switch {
	case errors.Is(err, errLeaseLost):
		log.Warn("lease_lost")
		return LeaseLost
	case ctx.Err() != nil:
		w.requeueForShutdown(ctx, claim)
		log.Info("job_outcome", "outcome", string(Requeued))
		return Requeued
	case errors.As(err, &perr):
		return w.finish(ctx, claim, perr)
	case errors.Is(err, storage.ErrWrite), errors.Is(err, storage.ErrTooLarge), errors.Is(err, storage.ErrInvalidKey):
		return w.finish(ctx, claim, planet.NewError(planet.CodeArtifactFailed))
	case db.IsTransient(err):
		log.Warn("job_abandoned_infrastructure_error", "error", err)
		return Abandoned
	default:
		log.Error("job_failed_unexpectedly", "error", err)
		return w.finish(ctx, claim, planet.NewError(planet.CodeInternalError))
	}
}
