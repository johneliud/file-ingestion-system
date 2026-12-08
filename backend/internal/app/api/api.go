package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	platformapp "github.com/johneliud/file-ingestion-system/backend/internal/app"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/database"
)

// Server is the HTTP server contract required by the API application. The
// implementation lives in the transport layer so that the application package
// stays independent of any HTTP framework.
type Server interface {
	Run() error
	Shutdown(ctx context.Context) error
}

// ServerFactory builds the HTTP server of the API application. The
// authenticator may be nil; auth routes are only mounted when it is set.
type ServerFactory func(cfg config.APIConfig, logger *slog.Logger, check func(ctx context.Context) error, authenticator *auth.Authenticator) Server

// Application owns the API process dependencies and lifecycle.
type Application struct {
	logger          *slog.Logger
	server          Server
	auth            *auth.Authenticator
	closeAuth       func() error
	closePool       func()
	shutdownTimeout time.Duration
}

// New creates and initializes an API application.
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

	server := newServer(cfg, dependencies.Logger, func(ctx context.Context) error {
		return database.VerifyConnection(ctx, pool)
	}, authenticator)

	return &Application{
		logger:          dependencies.Logger,
		server:          server,
		auth:            authenticator,
		closeAuth:       authenticator.Close,
		closePool:       pool.Close,
		shutdownTimeout: cfg.ShutdownTimeout,
	}, nil
}

// Logger returns the application logger.
func (a *Application) Logger() *slog.Logger {
	return a.logger
}

// Auth returns the initialized LimenAuth instance.
func (a *Application) Auth() *auth.Authenticator {
	return a.auth
}

// Run serves HTTP requests until the process is terminated and then performs
// the graceful shutdown sequence.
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
		// Collect a server error that raced with the termination signal so
		// that it is not silently discarded.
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

// Shutdown stops the HTTP server, closes the authenticator, and closes the
// database pool. The pool is closed only after the HTTP server and authenticator
// stopped so that in-flight requests can still use them. Authenticator and pool
// cleanup are each bounded by the configured shutdown timeout.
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
