package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	platformapp "github.com/johneliud/file-ingestion-system/backend/internal/app"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/database"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

// Server is the HTTP server contract required by the API application; the implementation lives in the transport layer to keep this package HTTP-framework independent.
type Server interface {
	Run() error
	Shutdown(ctx context.Context) error
}

// ServerFactory builds the HTTP server of the API application; the authenticator may be nil, leaving auth routes unmounted, and the document collaborators may be nil, leaving the document routes unmounted.
type ServerFactory func(cfg config.APIConfig, logger *slog.Logger, check func(ctx context.Context) error, authenticator *auth.Authenticator, repository *documents.Repository, jobs *jobs.Repository, store storage.ObjectStorage, summaryRepository *summaries.Repository) Server

type Application struct {
	logger          *slog.Logger
	server          Server
	auth            *auth.Authenticator
	closeAuth       func() error
	closePool       func()
	shutdownTimeout time.Duration
}

func New(ctx context.Context, cfg config.APIConfig, newServer ServerFactory) (*Application, error) {
	if cfg.ShutdownTimeout <= 0 {
		return nil, errors.New("initialize API application: shutdown timeout must be positive")
	}
	if newServer == nil {
		return nil, errors.New("initialize API application: server factory is required")
	}

	dependencies, err := platformapp.Initialize(ctx, cfg.Shared.Log, cfg.Shared.Database)
	if err != nil {
		return nil, fmt.Errorf("initialize API application: %w", err)
	}

	pool := dependencies.Pool
	authenticator, err := auth.New(cfg.Auth, pool)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("initialize API application: %w", err)
	}

	store, err := storage.NewMinioStore(cfg.Storage)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize API application: %w", err),
			abandonInitialization(authenticator.Close, poolCloser(pool)))
	}

	repository, err := documents.NewRepository(pool)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize API application: %w", err),
			abandonInitialization(authenticator.Close, poolCloser(pool)))
	}

	jobRepository, err := jobs.NewRepository(pool, jobs.Options{
		MaxAttempts:      cfg.Shared.Jobs.MaxAttempts,
		LeaseDuration:    cfg.Shared.Jobs.LeaseDuration,
		FirstRetryDelay:  cfg.Shared.Jobs.FirstRetryDelay,
		SecondRetryDelay: cfg.Shared.Jobs.SecondRetryDelay,
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize API application: %w", err),
			abandonInitialization(authenticator.Close, poolCloser(pool)))
	}

	summaryRepository, err := summaries.NewRepository(pool)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("initialize API application: %w", err),
			abandonInitialization(authenticator.Close, poolCloser(pool)))
	}

	server := newServer(cfg, dependencies.Logger, func(ctx context.Context) error {
		return database.VerifyConnection(ctx, pool)
	}, authenticator, repository, jobRepository, store, summaryRepository)

	return &Application{
		logger:          dependencies.Logger,
		server:          server,
		auth:            authenticator,
		closeAuth:       authenticator.Close,
		closePool:       pool.Close,
		shutdownTimeout: cfg.ShutdownTimeout,
	}, nil
}

// abandonInitialization closes the authenticator and the pool a failed start already built, so a failed start leaves no open handle behind.
func abandonInitialization(closeAuth func() error, closePool func() error) error {
	return errors.Join(closeAuth(), closePool())
}

// poolCloser adapts the pool close, which pgx exposes without an error, into the closer shape abandonInitialization joins.
func poolCloser(pool *pgxpool.Pool) func() error {
	return func() error {
		pool.Close()
		return nil
	}
}

func (a *Application) Logger() *slog.Logger {
	return a.logger
}

func (a *Application) Auth() *auth.Authenticator {
	return a.auth
}

func (a *Application) Run(ctx context.Context) error {
	a.logger.Info("API application started")

	serverResult := make(chan error, 1)
	go func() {
		serverResult <- a.server.Run()
	}()

	var runError error
	serverStopped := false
	select {
	case <-ctx.Done():
	case err := <-serverResult:
		runError = err
		serverStopped = true
	}

	shutdownContext, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
	defer cancel()

	shutdownError := a.Shutdown(shutdownContext)

	if !serverStopped {
		// Collect a server error that raced with the termination signal.
		select {
		case err := <-serverResult:
			runError = err
		case <-shutdownContext.Done():
			runError = errors.Join(runError, errors.New("HTTP server did not stop before the shutdown deadline"))
		}
	}

	if runError != nil {
		return errors.Join(fmt.Errorf("run HTTP server: %w", runError), shutdownError)
	}
	if shutdownError != nil {
		return fmt.Errorf("shutdown API application: %w", shutdownError)
	}
	return nil
}

// Shutdown stops the HTTP server, then closes the authenticator and the pool so in-flight requests can still use them.
func (a *Application) Shutdown(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("shutdown API application: %w", err)
	}

	var shutdownError error
	if err := a.server.Shutdown(ctx); err != nil {
		shutdownError = fmt.Errorf("shutdown HTTP server: %w", err)
	}

	authContext, cancelAuth := context.WithTimeout(context.Background(), a.shutdownTimeout)
	defer cancelAuth()

	if err := a.closeAuthenticatorWithin(authContext); err != nil {
		shutdownError = errors.Join(shutdownError, fmt.Errorf("close authenticator: %w", err))
	}

	poolContext, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
	defer cancel()

	poolError := a.closePoolWithin(poolContext)
	if poolError != nil {
		poolError = fmt.Errorf("close database pool: %w", poolError)
	}

	return errors.Join(shutdownError, poolError)
}

func (a *Application) closeAuthenticatorWithin(ctx context.Context) error {
	if a.closeAuth == nil {
		return nil
	}

	closed := make(chan error, 1)
	go func() {
		closed <- a.closeAuth()
	}()

	select {
	case err := <-closed:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Application) closePoolWithin(ctx context.Context) error {
	closed := make(chan struct{})
	go func() {
		a.closePool()
		close(closed)
	}()

	select {
	case <-closed:
		a.logger.Info("API application stopped")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
