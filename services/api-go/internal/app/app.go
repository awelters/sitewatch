// Package app wires configuration into the long-lived dependencies shared by the API and worker
// processes: the database pool, the imagery provider and the artifact store.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/awelters/sitewatch/services/api-go/internal/config"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/service"
	"github.com/awelters/sitewatch/services/api-go/internal/storage"
)

// Runtime holds the process-wide dependencies.
type Runtime struct {
	Config   config.Config
	Pool     *pgxpool.Pool
	Provider planet.Provider
	Store    *storage.Store
	Log      *slog.Logger
}

// BuildProvider selects the provider. Live mode must be requested explicitly and needs credentials
// from a file outside the repository; nothing silently falls back to it.
func BuildProvider(cfg config.Config, log *slog.Logger) (planet.Provider, error) {
	if cfg.PlanetMode == config.PlanetModeFake {
		fake, err := planet.NewFake(planet.ResolveFixturesDir(cfg.FixturesDir))
		if err != nil {
			return nil, fmt.Errorf("build fake provider: %w", err)
		}
		return fake, nil
	}
	if cfg.PlanetCredentialsFile == "" {
		return nil, errors.New("SITEWATCH_PLANET_MODE=live needs SITEWATCH_PLANET_CREDENTIALS_FILE (a JSON file outside the repository)")
	}
	creds, err := planet.LoadCredentials(cfg.PlanetCredentialsFile)
	if err != nil {
		return nil, fmt.Errorf("load credentials: %w", err)
	}
	return planet.NewSandbox(planet.NewHTTPClient(), creds, planet.SandboxOptions{
		RenderPixels: cfg.LiveRenderPixels,
		MaxPages:     cfg.LiveMaxSearchPages,
		Logger:       log,
	}), nil
}

// NewPool builds a pool that connects lazily (MinConns 0), so a process starts - and liveness
// answers - while the database is still down.
func NewPool(ctx context.Context, cfg config.Config, applicationName string) (*pgxpool.Pool, error) {
	pc, err := pgxpool.ParseConfig(cfg.DatabaseURL.Reveal())
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	pc.MaxConns = int32(cfg.DBPoolMaxSize) //nolint:gosec // validated to 1..100
	pc.MinConns = 0
	pc.ConnConfig.ConnectTimeout = config.Seconds(cfg.DBConnectTimeoutSeconds)
	if pc.ConnConfig.RuntimeParams == nil {
		pc.ConnConfig.RuntimeParams = map[string]string{}
	}
	pc.ConnConfig.RuntimeParams["application_name"] = applicationName
	// A statement that runs longer than the command timeout is canceled by the server.
	pc.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(config.Seconds(cfg.DBCommandTimeoutSeconds).Milliseconds(), 10)
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	return pool, nil
}

// New builds the runtime; the provider and the store are checked before any connection is made.
func New(ctx context.Context, cfg config.Config, log *slog.Logger, applicationName string) (*Runtime, error) {
	provider, err := BuildProvider(cfg, log)
	if err != nil {
		return nil, err
	}
	store, err := storage.Open(cfg.ArtifactDir)
	if err != nil {
		return nil, fmt.Errorf("open artifact store: %w", err)
	}
	pool, err := NewPool(ctx, cfg, applicationName)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return &Runtime{Config: cfg, Pool: pool, Provider: provider, Store: store, Log: log}, nil
}

// Close releases the pool and the store.
func (r *Runtime) Close() {
	r.Pool.Close()
	_ = r.Store.Close()
}

// Service builds the application service over this runtime.
func (r *Runtime) Service() *service.Service {
	return service.New(r.Pool, service.Options{
		Provider:         r.Provider,
		Store:            r.Store,
		JobMaxAttempts:   int32(r.Config.JobMaxAttempts), //nolint:gosec // validated to 1..20
		ReadinessTimeout: config.Seconds(r.Config.ReadinessTimeoutSeconds),
		Logger:           r.Log,
	})
}
