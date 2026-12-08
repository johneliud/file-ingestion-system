package worker

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	platformapp "github.com/johneliud/file-ingestion-system/backend/internal/app"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

type Application struct {
	logger *slog.Logger
	pool   *pgxpool.Pool
}

func New(ctx context.Context, cfg config.WorkerConfig) (*Application, error) {
	dependencies, err := platformapp.Initialize(ctx, cfg.Shared.Log, cfg.Shared.Database)
	if err != nil {
		return nil, fmt.Errorf("initialize worker application: %w", err)
	}

	return &Application{logger: dependencies.Logger, pool: dependencies.Pool}, nil
}

func (a *Application) Logger() *slog.Logger {
	return a.logger
}

// Run waits for termination; job execution is intentionally not implemented yet.
func (a *Application) Run(ctx context.Context) error {
	a.logger.Info("worker application started")

	<-ctx.Done()
	a.pool.Close()
	a.logger.Info("worker application stopped")
	return nil
}
