// Package service holds the business rules and orchestration: validation that needs the database,
// transactions, the idempotency protocol and the mapping between generated database rows and
// generated API transport models. Handlers stay thin; SQL lives only in the generated dbgen calls.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/awelters/sitewatch/services/api-go/internal/db"
	"github.com/awelters/sitewatch/services/api-go/internal/db/dbgen"
	"github.com/awelters/sitewatch/services/api-go/internal/domain"
	"github.com/awelters/sitewatch/services/api-go/internal/logging"
	"github.com/awelters/sitewatch/services/api-go/internal/planet"
	"github.com/awelters/sitewatch/services/api-go/internal/storage"
)

// Options configures a Service.
type Options struct {
	Provider         planet.Provider
	Store            *storage.Store
	Clock            func() time.Time
	JobMaxAttempts   int32
	ReadinessTimeout time.Duration
	Logger           *slog.Logger
}

// Service is the application core shared by the HTTP handlers.
type Service struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	opts Options
}

// New builds a Service over a (lazily connecting) pool.
func New(pool *pgxpool.Pool, opts Options) *Service {
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	if opts.JobMaxAttempts == 0 {
		opts.JobMaxAttempts = 3
	}
	if opts.ReadinessTimeout == 0 {
		opts.ReadinessTimeout = 2 * time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Service{pool: pool, q: dbgen.New(pool), opts: opts}
}

func (s *Service) now() time.Time { return s.opts.Clock().UTC() }

// inTx runs fn in a transaction: commit on success, rollback on any error (including a canceled
// context). The rollback uses its own short deadline so it still reaches the server.
func (s *Service) inTx(ctx context.Context, opts pgx.TxOptions, fn func(tx pgx.Tx, q *dbgen.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(rollbackCtx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			s.opts.Logger.Warn("rollback_failed", "error", err)
		}
	}()
	if err := fn(tx, s.q.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// log returns the request-scoped logger when the context carries one.
func (s *Service) log(ctx context.Context) *slog.Logger {
	return logging.FromContextOr(ctx, s.opts.Logger)
}

// Classify turns an error from a service call into the application error to answer with. Domain
// errors pass through; infrastructure trouble is a retryable 503; anything else is a safe 500.
func Classify(err error) *domain.Error {
	var appErr *domain.Error
	switch {
	case errors.As(err, &appErr):
		return appErr
	case errors.Is(err, context.Canceled), db.IsTransient(err):
		return domain.Unavailable()
	default:
		return domain.Internal()
	}
}
