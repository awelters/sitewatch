package worker_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/storage"
	"github.com/awelters/sitewatch/services/api-go/internal/testenv"
	"github.com/awelters/sitewatch/services/api-go/internal/worker"
)

var (
	bg = context.Background()
	t0 = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
)

func claim(t *testing.T, w *worker.Worker, owner string) *dbgen.ClaimNextJobRow {
	t.Helper()
	c, err := w.ClaimNext(bg, owner)
	require.NoError(t, err)
	return c
}

func storedKeys(t *testing.T, e *testenv.Env) []string {
	t.Helper()
	files, err := e.Store.List()
	require.NoError(t, err)
	keys := make([]string, 0, len(files))
	for _, f := range files {
		keys = append(keys, f.Key)
	}
	return keys
}

func artifactRows(t *testing.T, e *testenv.Env) int {
	t.Helper()
	var n int
	require.NoError(t, e.Pool.QueryRow(bg, "SELECT count(*) FROM artifacts").Scan(&n))
	return n
}

func TestJobSucceedsAndPublishesAttemptSpecificArtifacts(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	queued := e.Queued(t, "worker ok")
	c := claim(t, e.Worker, "w1")
	require.NotNil(t, c)
	require.NotNil(t, c.LeaseToken)
	assert.EqualValues(t, 1, c.Attempts)
	assert.Equal(t, apigen.JobState("running"), apigen.JobState(c.State))

	assert.Equal(t, worker.Succeeded, e.Worker.ProcessJob(bg, *c))

	cmp, err := e.Service.GetComparison(bg, queued.ComparisonId)
	require.NoError(t, err)
	require.Len(t, cmp.Artifacts, 2)
	require.NotNil(t, cmp.Provenance.RenderedAt)
	assert.Equal(t, []string{"synthetic-scene-0001", "synthetic-scene-0006"}, cmp.Provenance.SourceItemIds)

	var keys []string
	rows, err := e.Pool.Query(bg, "SELECT storage_key FROM artifacts ORDER BY role DESC")
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		keys = append(keys, k)
	}
	assert.Equal(t, []string{
		storage.Key(queued.ComparisonId, 1, "before"),
		storage.Key(queued.ComparisonId, 1, "after"),
	}, keys, "the attempt is part of every storage key")
	assert.ElementsMatch(t, keys, storedKeys(t, e))

	var owner, token any
	require.NoError(t, e.Pool.QueryRow(bg, "SELECT lease_owner, lease_token FROM jobs").Scan(&owner, &token))
	assert.Nil(t, owner)
	assert.Nil(t, token, "the lease is cleared on completion")
	assert.Empty(t, e.RunNext(t), "nothing is left to claim")
}

func TestImmediateFailuresAreNotRetried(t *testing.T) {
	for name, want := range map[string]planet.FailureCode{
		"fake-outcome:processing-failed": planet.CodeProcessingFailed,
		"fake-outcome:render-denied":     planet.CodeUpstreamDenied,
	} {
		e := testenv.New(t, testenv.Options{})
		queued := e.Queued(t, name)
		assert.Equal(t, worker.Failed, e.RunNext(t), name)

		job := e.Job(t, queued.JobId)
		assert.Equal(t, apigen.Failed, job.State)
		assert.Equal(t, 1, job.Attempts)
		require.NotNil(t, job.Failure)
		assert.Equal(t, apigen.JobFailureCode(want), job.Failure.Code)
		assert.False(t, job.Failure.Retryable)
		assert.Equal(t, planet.SafeMessage(want), job.Failure.Message)
		assert.NotNil(t, job.FinishedAt)
		assert.Nil(t, job.NextAttemptAt)
		assert.Equal(t, 0, artifactRows(t, e))
		assert.Empty(t, storedKeys(t, e))
		assert.Empty(t, e.RunNext(t), "a failed job is terminal")

		cmp, err := e.Service.GetComparison(bg, queued.ComparisonId)
		require.NoError(t, err)
		assert.Empty(t, cmp.Artifacts)
		assert.Nil(t, cmp.Provenance.RenderedAt)
	}
}

func TestRetryableFailuresBackOffThenFailRetryable(t *testing.T) {
	for name, want := range map[string]planet.FailureCode{
		"fake-outcome:render-timeout":      planet.CodeUpstreamTimeout,
		"fake-outcome:render-rate-limited": planet.CodeUpstreamRateLimited,
	} {
		clk := testenv.NewClock(t0)
		settings := testenv.DefaultSettings()
		settings.RetryBackoff = 0 // the fake-mode default: one second
		e := testenv.New(t, testenv.Options{Clock: clk.Now, WorkerSettings: &settings})
		queued := e.Queued(t, name)

		assert.Equal(t, worker.RetryScheduled, e.RunNext(t), name)
		job := e.Job(t, queued.JobId)
		assert.Equal(t, apigen.Queued, job.State)
		assert.Equal(t, 1, job.Attempts)
		require.NotNil(t, job.NextAttemptAt)
		assert.Equal(t, t0.Add(time.Second), *job.NextAttemptAt, "one second of back-off in fake mode")
		assert.Nil(t, job.Failure)

		assert.Empty(t, e.RunNext(t), "not claimable before the back-off elapses")
		clk.Advance(999 * time.Millisecond)
		assert.Empty(t, e.RunNext(t))
		clk.Advance(time.Millisecond)
		assert.Equal(t, worker.RetryScheduled, e.RunNext(t))
		assert.Equal(t, 2, e.Job(t, queued.JobId).Attempts)

		clk.Advance(time.Second)
		assert.Equal(t, worker.Failed, e.RunNext(t), "the third attempt exhausts max_attempts")
		job = e.Job(t, queued.JobId)
		assert.Equal(t, apigen.Failed, job.State)
		assert.Equal(t, 3, job.Attempts)
		require.NotNil(t, job.Failure)
		assert.Equal(t, apigen.JobFailureCode(want), job.Failure.Code)
		assert.True(t, job.Failure.Retryable, "retryable by the user, even though the retries ran out")
		assert.Equal(t, planet.SafeMessage(want), job.Failure.Message)
		clk.Advance(time.Hour)
		assert.Empty(t, e.RunNext(t))
	}
}

func TestStaleWorkerCannotPublishAReclaimedJob(t *testing.T) {
	clk := testenv.NewClock(t0)
	e := testenv.New(t, testenv.Options{Clock: clk.Now})
	queued := e.Queued(t, "stale")

	a := claim(t, e.Worker, "same-label")
	require.NotNil(t, a)
	clk.Advance(6 * time.Second) // A's five-second lease expires while it works
	b := claim(t, e.Worker, "same-label")
	require.NotNil(t, b, "an expired lease is reclaimed")
	assert.EqualValues(t, 2, b.Attempts)
	assert.NotEqual(t, *a.LeaseToken, *b.LeaseToken, "every claim has its own fencing token, even for the same owner label")

	assert.Equal(t, worker.LeaseLost, e.Worker.ProcessJob(bg, *a), "the stale worker's publication is rejected")
	assert.Empty(t, storedKeys(t, e), "...and the files it wrote are removed")
	assert.Equal(t, 0, artifactRows(t, e))
	job := e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Running, job.State, "the new owner's job is untouched")
	assert.Equal(t, 2, job.Attempts)

	assert.Equal(t, worker.Succeeded, e.Worker.ProcessJob(bg, *b))
	assert.ElementsMatch(t, []string{
		storage.Key(queued.ComparisonId, 2, "before"), storage.Key(queued.ComparisonId, 2, "after"),
	}, storedKeys(t, e))
}

func TestStaleWorkerCannotRecordAProviderFailureEither(t *testing.T) {
	clk := testenv.NewClock(t0)
	e := testenv.New(t, testenv.Options{Clock: clk.Now})
	queued := e.Queued(t, "fake-outcome:render-denied")
	a := claim(t, e.Worker, "w")
	clk.Advance(6 * time.Second)
	b := claim(t, e.Worker, "w")
	require.NotNil(t, b)

	assert.Equal(t, worker.LeaseLost, e.Worker.ProcessJob(bg, *a), "failing a job needs the current token too")
	job := e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Running, job.State)
	assert.Nil(t, job.Failure)
}

func TestExpiredLeaseIsReclaimedAfterAWorkerExit(t *testing.T) {
	clk := testenv.NewClock(t0)
	e := testenv.New(t, testenv.Options{Clock: clk.Now})
	queued := e.Queued(t, "exit")

	first := claim(t, e.Worker, "worker-that-dies")
	require.NotNil(t, first)
	assert.Nil(t, claim(t, e.Worker, "other"), "a live lease is not stolen")
	clk.Advance(4 * time.Second)
	assert.Nil(t, claim(t, e.Worker, "other"))
	clk.Advance(2 * time.Second)

	second := claim(t, e.Worker, "survivor")
	require.NotNil(t, second)
	assert.EqualValues(t, 2, second.Attempts)
	assert.Equal(t, worker.Succeeded, e.Worker.ProcessJob(bg, *second))
	job := e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Succeeded, job.State)
	assert.Equal(t, 2, job.Attempts)
}

func TestFinalAttemptExpiryIsFailedBySweep(t *testing.T) {
	clk := testenv.NewClock(t0)
	e := testenv.New(t, testenv.Options{Clock: clk.Now})
	queued := e.Queued(t, "exhausted")
	for attempt := 1; attempt <= 3; attempt++ {
		c := claim(t, e.Worker, "dies")
		require.NotNil(t, c, "attempt %d", attempt)
		clk.Advance(6 * time.Second)
	}
	assert.Nil(t, claim(t, e.Worker, "late"), "no attempts are left to claim")
	assert.Equal(t, apigen.Running, e.Job(t, queued.JobId).State, "...but the job still looks running")

	failed, err := e.Worker.SweepExpired(bg)
	require.NoError(t, err)
	assert.EqualValues(t, 1, failed)
	job := e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Failed, job.State)
	require.NotNil(t, job.Failure)
	assert.Equal(t, apigen.JobFailureCodeInternalError, job.Failure.Code)
	assert.True(t, job.Failure.Retryable)
	failed, err = e.Worker.SweepExpired(bg)
	require.NoError(t, err)
	assert.Zero(t, failed, "the sweep is idempotent")
}

func TestSweepLeavesLiveAndNonFinalLeasesAlone(t *testing.T) {
	clk := testenv.NewClock(t0)
	e := testenv.New(t, testenv.Options{Clock: clk.Now})
	queued := e.Queued(t, "sweep")
	require.NotNil(t, claim(t, e.Worker, "w"))
	failed, err := e.Worker.SweepExpired(bg)
	require.NoError(t, err)
	assert.Zero(t, failed, "a live lease")
	clk.Advance(time.Minute)
	failed, err = e.Worker.SweepExpired(bg)
	require.NoError(t, err)
	assert.Zero(t, failed, "an expired lease with attempts left is reclaimed, not failed")
	assert.Equal(t, apigen.Running, e.Job(t, queued.JobId).State)
}

// slowProvider wraps the fake with hooks around Render.
type hookProvider struct {
	planet.Provider
	render func(ctx context.Context, r planet.RenderRequest) (planet.RenderedImage, error)
}

func (h hookProvider) Render(ctx context.Context, r planet.RenderRequest) (planet.RenderedImage, error) {
	return h.render(ctx, r)
}

func fakeProvider(t *testing.T) planet.Provider {
	t.Helper()
	f, err := planet.NewFake(filepath.Join("..", "..", "..", "..", "fixtures", "planet"))
	require.NoError(t, err)
	return f
}

func TestPublicationIsAllOrNothing(t *testing.T) {
	fake := fakeProvider(t)
	calls := 0
	provider := hookProvider{Provider: fake, render: func(ctx context.Context, r planet.RenderRequest) (planet.RenderedImage, error) {
		img, err := fake.Render(ctx, r)
		calls++
		if calls%2 == 0 {
			img.Width = 0 // violates artifacts_dimensions on the second artifact
		}
		return img, err
	}}
	e := testenv.New(t, testenv.Options{Provider: provider})
	queued := e.Queued(t, "atomic")

	assert.Equal(t, worker.Failed, e.RunNext(t))
	assert.Equal(t, 0, artifactRows(t, e), "the first artifact was rolled back with the second")
	assert.Empty(t, storedKeys(t, e), "files of the failed publication are removed")
	cmp, err := e.Service.GetComparison(bg, queued.ComparisonId)
	require.NoError(t, err)
	assert.Nil(t, cmp.Provenance.RenderedAt, "provenance was rolled back too")
	job := e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Failed, job.State)
	require.NotNil(t, job.Failure)
	assert.Equal(t, apigen.JobFailureCodeInternalError, job.Failure.Code)
	assert.Equal(t, planet.SafeMessage(planet.CodeInternalError), job.Failure.Message)
	assert.False(t, job.Failure.Retryable)
}

func TestUnexpectedErrorsFailTheJobWithASafeMessage(t *testing.T) {
	fake := fakeProvider(t)
	provider := hookProvider{Provider: fake, render: func(context.Context, planet.RenderRequest) (planet.RenderedImage, error) {
		return planet.RenderedImage{}, errors.New("kaboom: Authorization: Bearer abc.def password=hunter2")
	}}
	e := testenv.New(t, testenv.Options{Provider: provider})
	queued := e.Queued(t, "kaboom")
	assert.Equal(t, worker.Failed, e.RunNext(t))
	job := e.Job(t, queued.JobId)
	require.NotNil(t, job.Failure)
	assert.Equal(t, apigen.JobFailureCodeInternalError, job.Failure.Code)
	assert.NotContains(t, job.Failure.Message, "kaboom")
	logs := e.Logs.String()
	assert.NotContains(t, logs, "abc.def", "credentials are scrubbed from the log")
	assert.NotContains(t, logs, "hunter2")
}

func TestInfrastructureTroubleAbandonsTheAttemptAndTheLeaseExpires(t *testing.T) {
	clk := testenv.NewClock(t0)
	fake := fakeProvider(t)
	fail := true
	provider := hookProvider{Provider: fake, render: func(ctx context.Context, r planet.RenderRequest) (planet.RenderedImage, error) {
		if fail {
			return planet.RenderedImage{}, fmt.Errorf("render: %w", io.ErrUnexpectedEOF)
		}
		return fake.Render(ctx, r)
	}}
	e := testenv.New(t, testenv.Options{Provider: provider, Clock: clk.Now})
	queued := e.Queued(t, "outage")

	assert.Equal(t, worker.Abandoned, e.RunNext(t))
	assert.Equal(t, apigen.Running, e.Job(t, queued.JobId).State, "not a job failure: the lease simply expires")
	fail = false
	clk.Advance(6 * time.Second)
	assert.Equal(t, worker.Succeeded, e.RunNext(t))
	assert.Equal(t, 2, e.Job(t, queued.JobId).Attempts)
}

func TestArtifactStoreFailureFailsTheJobAsArtifactFailed(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	queued := e.Queued(t, "store")
	// A file where the store needs a directory makes every write fail.
	require.NoError(t, os.WriteFile(filepath.Join(e.StoreDir, "comparisons"), []byte("in the way"), 0o600))

	assert.Equal(t, worker.Failed, e.RunNext(t))
	job := e.Job(t, queued.JobId)
	require.NotNil(t, job.Failure)
	assert.Equal(t, apigen.JobFailureCodeArtifactFailed, job.Failure.Code)
	assert.False(t, job.Failure.Retryable)
	assert.Equal(t, planet.SafeMessage(planet.CodeArtifactFailed), job.Failure.Message)
	assert.Equal(t, 0, artifactRows(t, e))
}

func TestConcurrentClaimsGiveTheJobToExactlyOneWorker(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	e.Queued(t, "claim race")
	const n = 8
	claims := make([]*dbgen.ClaimNextJobRow, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c, err := e.NewWorker(nil).ClaimNext(bg, fmt.Sprintf("racer-%d", i))
			assert.NoError(t, err)
			claims[i] = c
		}()
	}
	close(start)
	wg.Wait()
	won := 0
	for _, c := range claims {
		if c != nil {
			won++
		}
	}
	assert.Equal(t, 1, won)
}

func TestHeartbeatKeepsASlowJobAlive(t *testing.T) {
	settings := testenv.DefaultSettings()
	settings.Lease = 600 * time.Millisecond
	settings.Heartbeat = 100 * time.Millisecond
	fake := fakeProvider(t)
	provider := hookProvider{Provider: fake, render: func(ctx context.Context, r planet.RenderRequest) (planet.RenderedImage, error) {
		select {
		case <-time.After(700 * time.Millisecond): // each render outlives the lease
		case <-ctx.Done():
			return planet.RenderedImage{}, fmt.Errorf("render: %w", ctx.Err())
		}
		return fake.Render(ctx, r)
	}}
	e := testenv.New(t, testenv.Options{Provider: provider, WorkerSettings: &settings})
	queued := e.Queued(t, "slow")
	assert.Equal(t, worker.Succeeded, e.RunNext(t))
	assert.Equal(t, 1, e.Job(t, queued.JobId).Attempts, "the lease was extended, so nobody reclaimed the job")
}

func TestLosingTheLeaseCancelsTheWork(t *testing.T) {
	clk := testenv.NewClock(t0)
	settings := testenv.DefaultSettings()
	settings.Lease = time.Second
	settings.Heartbeat = 50 * time.Millisecond
	entered := make(chan struct{})
	var once sync.Once
	var providerErr error
	fake := fakeProvider(t)
	provider := hookProvider{Provider: fake, render: func(ctx context.Context, _ planet.RenderRequest) (planet.RenderedImage, error) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		providerErr = ctx.Err()
		return planet.RenderedImage{}, fmt.Errorf("render: %w", ctx.Err())
	}}
	e := testenv.New(t, testenv.Options{Provider: provider, Clock: clk.Now, WorkerSettings: &settings})
	e.Queued(t, "lost")
	c := claim(t, e.Worker, "w")
	require.NotNil(t, c)

	done := make(chan worker.Outcome, 1)
	go func() { done <- e.Worker.ProcessJob(bg, *c) }()
	<-entered
	clk.Advance(time.Hour) // the lease runs out while the provider call is in flight

	select {
	case outcome := <-done:
		assert.Equal(t, worker.LeaseLost, outcome)
		assert.ErrorIs(t, providerErr, context.Canceled, "the in-flight provider call was canceled")
	case <-time.After(5 * time.Second):
		t.Fatal("the work was not canceled after the lease was lost")
	}
}

func TestNoConnectionOrTransactionIsHeldWhileTheProviderWorks(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	fake := fakeProvider(t)
	provider := hookProvider{Provider: fake, render: func(ctx context.Context, r planet.RenderRequest) (planet.RenderedImage, error) {
		once.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
		}
		return fake.Render(ctx, r)
	}}
	e := testenv.New(t, testenv.Options{Provider: provider})
	e.Queued(t, "no tx")
	c := claim(t, e.Worker, "w")
	require.NotNil(t, c)

	done := make(chan worker.Outcome, 1)
	go func() { done <- e.Worker.ProcessJob(bg, *c) }()
	<-entered

	var inTx, active int
	require.NoError(t, e.Pool.QueryRow(bg, `SELECT
		count(*) FILTER (WHERE state LIKE 'idle in transaction%'),
		count(*) FILTER (WHERE state = 'active' AND pid <> pg_backend_pid())
		FROM pg_stat_activity WHERE datname = current_database()`).Scan(&inTx, &active))
	assert.Zero(t, inTx, "no open transaction during the provider call")
	assert.Zero(t, active, "no running statement during the provider call")
	close(release)
	assert.Equal(t, worker.Succeeded, <-done)
}

func TestShutdownRequeuesInterruptedWork(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	fake := fakeProvider(t)
	provider := hookProvider{Provider: fake, render: func(ctx context.Context, _ planet.RenderRequest) (planet.RenderedImage, error) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return planet.RenderedImage{}, fmt.Errorf("render: %w", ctx.Err())
	}}
	e := testenv.New(t, testenv.Options{Provider: provider})
	queued := e.Queued(t, "shutdown")
	c := claim(t, e.Worker, "w")
	require.NotNil(t, c)

	ctx, cancel := context.WithCancel(bg)
	done := make(chan worker.Outcome, 1)
	go func() { done <- e.Worker.ProcessJob(ctx, *c) }()
	<-entered
	cancel()
	assert.Equal(t, worker.Requeued, <-done)

	job := e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Queued, job.State, "back in the queue at once, not after the lease")
	assert.Equal(t, 1, job.Attempts)
	assert.Empty(t, storedKeys(t, e))
	again := claim(t, e.Worker, "next")
	require.NotNil(t, again)
	assert.EqualValues(t, 2, again.Attempts)
}

func TestRunProcessesJobsAndStopsGracefully(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	ok := e.Queued(t, "run ok")
	retry := e.Queued(t, "fake-outcome:render-timeout")

	ctx, cancel := context.WithCancel(bg)
	stopped := make(chan struct{})
	go func() { e.Worker.Run(ctx, "loop"); close(stopped) }()

	require.Eventually(t, func() bool {
		return e.Job(t, ok.JobId).State == apigen.Succeeded && e.Job(t, retry.JobId).State == apigen.Failed
	}, 20*time.Second, 50*time.Millisecond)
	assert.Equal(t, 3, e.Job(t, retry.JobId).Attempts)

	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not stop")
	}
	assert.Contains(t, e.Logs.String(), "worker_started")
	assert.Contains(t, e.Logs.String(), "worker_stopped")
}

func TestRunLetsAJobFinishWithinTheShutdownGrace(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	fake := fakeProvider(t)
	provider := hookProvider{Provider: fake, render: func(ctx context.Context, r planet.RenderRequest) (planet.RenderedImage, error) {
		once.Do(func() { close(entered) })
		time.Sleep(300 * time.Millisecond) // deliberately ignores cancellation: finishes inside the grace
		return fake.Render(context.WithoutCancel(ctx), r)
	}}
	e := testenv.New(t, testenv.Options{Provider: provider})
	queued := e.Queued(t, "grace")

	ctx, cancel := context.WithCancel(bg)
	stopped := make(chan struct{})
	go func() { e.Worker.Run(ctx, "loop"); close(stopped) }()
	<-entered
	cancel()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not stop")
	}
	assert.Equal(t, apigen.Succeeded, e.Job(t, queued.JobId).State, "a job that finishes within the grace period completes")
}

func TestRunCancelsAJobThatOutlivesTheGraceAndRequeuesIt(t *testing.T) {
	settings := testenv.DefaultSettings()
	settings.ShutdownGrace = 100 * time.Millisecond
	entered := make(chan struct{})
	var once sync.Once
	fake := fakeProvider(t)
	provider := hookProvider{Provider: fake, render: func(ctx context.Context, _ planet.RenderRequest) (planet.RenderedImage, error) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return planet.RenderedImage{}, fmt.Errorf("render: %w", ctx.Err())
	}}
	e := testenv.New(t, testenv.Options{Provider: provider, WorkerSettings: &settings})
	queued := e.Queued(t, "grace expired")

	ctx, cancel := context.WithCancel(bg)
	stopped := make(chan struct{})
	go func() { e.Worker.Run(ctx, "loop"); close(stopped) }()
	<-entered
	cancel()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not stop")
	}
	job := e.Job(t, queued.JobId)
	assert.Equal(t, apigen.Queued, job.State)
	assert.Equal(t, 1, job.Attempts)
}

func TestSweepOrphansDeletesOnlyOldUnreferencedFiles(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	queued := e.Queued(t, "orphans")
	require.Equal(t, worker.Succeeded, e.RunNext(t))
	referenced := storedKeys(t, e)
	require.Len(t, referenced, 2)

	old := "comparisons/" + uuid.NewString() + "/attempt-1/before.png"
	recent := "comparisons/" + uuid.NewString() + "/attempt-1/before.png"
	require.NoError(t, e.Store.Put(old, []byte("orphan")))
	require.NoError(t, e.Store.Put(recent, []byte("orphan")))
	past := time.Now().Add(-3 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(e.StoreDir, filepath.FromSlash(old)), past, past))
	// Old but referenced: kept, whatever its age.
	require.NoError(t, os.Chtimes(filepath.Join(e.StoreDir, filepath.FromSlash(referenced[0])), past, past))

	deleted, err := e.Worker.SweepOrphans(bg, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	assert.ElementsMatch(t, append([]string{recent}, referenced...), storedKeys(t, e))

	cmp, err := e.Service.GetComparison(bg, queued.ComparisonId)
	require.NoError(t, err)
	_, _, err = e.Service.ReadArtifact(bg, cmp.Artifacts[0].Id)
	require.NoError(t, err, "published artifacts survive the sweep")
}
