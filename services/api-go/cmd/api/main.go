// Command api serves the SiteWatch HTTP API (the 12 contract operations at the unprefixed contract
// paths). Configuration comes from SITEWATCH_* environment variables; fake mode is the default.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/awelters/sitewatch/services/api-go/internal/app"
	"github.com/awelters/sitewatch/services/api-go/internal/config"
	"github.com/awelters/sitewatch/services/api-go/internal/httpapi"
	"github.com/awelters/sitewatch/services/api-go/internal/logging"
)

const shutdownTimeout = 20 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx)
	stop()
	os.Exit(code)
}

// run serves until ctx is canceled (SIGINT/SIGTERM in production) and returns the exit code.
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

	rt, err := app.New(ctx, cfg, log, "sitewatch-api")
	if err != nil {
		log.Error("start runtime", "error", err)
		return 1
	}
	defer rt.Close()

	srv := &http.Server{
		Addr: cfg.APIAddr,
		Handler: httpapi.NewHandler(rt.Service(), httpapi.Options{
			Logger:         log,
			RequestTimeout: config.Seconds(cfg.RequestTimeoutSeconds),
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	log.Info("api_started", "addr", cfg.APIAddr, "mode", cfg.PlanetMode)

	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("serve", "error", err)
			return 1
		}
	case <-ctx.Done():
		log.Info("api_stopping")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Error("shutdown", "error", err)
			return 1
		}
		log.Info("api_stopped")
	}
	return 0
}
