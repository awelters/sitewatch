// Command worker claims queued comparison jobs, renders both images and publishes the result. Run
// exactly one worker next to its matching API. Configuration comes from SITEWATCH_* variables.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/awelters/sitewatch/services/api-go/internal/app"
	"github.com/awelters/sitewatch/services/api-go/internal/config"
	"github.com/awelters/sitewatch/services/api-go/internal/logging"
	"github.com/awelters/sitewatch/services/api-go/internal/worker"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx)
	stop()
	os.Exit(code)
}

// run works until ctx is canceled (SIGINT/SIGTERM in production) and returns the exit code.
func run(ctx context.Context) int {
	log := logging.New(os.Stdout, "info")
	if err := config.LoadDotenv(); err != nil {
		log.Error("load dotenv", "error", err)
		return 1
	}
	cfg, err := config.Load()
	if err != nil {
		log.Error("load config", "error", err)
		return 1
	}
	log = logging.New(os.Stdout, cfg.LogLevel)
	slog.SetDefault(log)

	rt, err := app.New(ctx, cfg, log, "sitewatch-worker")
	if err != nil {
		log.Error("start runtime", "error", err)
		return 1
	}
	defer rt.Close()

	w := worker.New(worker.Deps{
		Pool:     rt.Pool,
		Provider: rt.Provider,
		Store:    rt.Store,
		Log:      log,
		Settings: worker.Settings{
			Lease:          config.Seconds(cfg.WorkerLeaseSeconds),
			Heartbeat:      config.Seconds(cfg.WorkerHeartbeatSeconds),
			Poll:           config.Seconds(cfg.WorkerPollIntervalSeconds),
			Sweep:          config.Seconds(cfg.WorkerSweepIntervalSeconds),
			ShutdownGrace:  config.Seconds(cfg.WorkerShutdownGraceSeconds),
			RetryBackoff:   config.Seconds(cfg.WorkerRetryBackoffSeconds),
			FakeMode:       cfg.PlanetMode == config.PlanetModeFake,
			OrphanInterval: config.Seconds(cfg.OrphanSweepIntervalSeconds),
			OrphanGrace:    config.Seconds(cfg.OrphanSweepGraceSeconds),
		},
	})
	w.Run(ctx, worker.NewID())
	return 0
}
