package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	platformapp "github.com/johneliud/file-ingestion-system/backend/internal/app"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// Application owns the API process dependencies and lifecycle.
type Application struct {
	logger          *slog.Logger
	closePool       func()
	shutdownTimeout time.Duration
}

// New creates and initializes an API application.
func New(ctx context.Context, cfg config.APIConfig) (*Application, error) {
	if cfg.ShutdownTimeout <= 0 {
		return nil, errors.New("initialize API application: shutdown timeout must be positive")
	}

	dependencies, err := platformapp.Initialize(ctx, cfg.Shared.Log, cfg.Shared.Database)
	if err != nil {
		return nil, fmt.Errorf("initialize API application: %w", err)
	}

	return &Application{
		logger:          dependencies.Logger,
		closePool:       dependencies.Pool.Close,
		shutdownTimeout: cfg.ShutdownTimeout,
	}, nil
}

// Logger returns the application logger.
func (a *Application) Logger() *slog.Logger {
	return a.logger
}

// Run waits for termination and then performs the graceful shutdown sequence.
func (a *Application) Run(ctx context.Context) error {
	a.logger.Info("API application started")

	<-ctx.Done()

	shutdownContext, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
	defer cancel()

	if err := a.Shutdown(shutdownContext); err != nil {
		return fmt.Errorf("shutdown API application: %w", err)
	}
	return nil
}

// Shutdown closes the database pool within the shutdown deadline.
func (a *Application) Shutdown(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("shutdown API application: %w", err)
	}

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
		return fmt.Errorf("shutdown API application: %w", ctx.Err())
	}
}
