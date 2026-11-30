package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/awelters/sitewatch/services/api-go/internal/httpapi/apigen"
	"github.com/awelters/sitewatch/services/api-go/internal/testenv"
)

func TestRunRejectsInvalidConfiguration(t *testing.T) {
	t.Setenv("SITEWATCH_WORKER_HEARTBEAT_SECONDS", "90")
	assert.Equal(t, 1, run(context.Background()), "the heartbeat must be shorter than the lease")
}

func TestRunRefusesLiveModeWithoutCredentials(t *testing.T) {
	t.Setenv("SITEWATCH_PLANET_MODE", "live")
	t.Setenv("SITEWATCH_PLANET_CREDENTIALS_FILE", t.TempDir()+"/missing.json")
	assert.Equal(t, 1, run(context.Background()))
}

func TestRunProcessesAJobAndStopsWhenTheContextIsCanceled(t *testing.T) {
	e := testenv.New(t, testenv.Options{})
	queued := e.Queued(t, "worker process")

	t.Setenv("SITEWATCH_DATABASE_URL", e.DBURL)
	t.Setenv("SITEWATCH_ARTIFACT_DIR", e.StoreDir)
	t.Setenv("SITEWATCH_WORKER_POLL_INTERVAL_SECONDS", "0.05")
	t.Setenv("SITEWATCH_LOG_LEVEL", "error")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exit := make(chan int, 1)
	go func() { exit <- run(ctx) }()

	require.Eventually(t, func() bool {
		return e.Job(t, queued.JobId).State == apigen.Succeeded
	}, 20*time.Second, 50*time.Millisecond, "the separate worker process loop renders the job")

	cancel()
	select {
	case code := <-exit:
		assert.Equal(t, 0, code)
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not stop")
	}
}
