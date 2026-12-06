package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/database"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
)

// Dependencies contains the infrastructure shared by the API and worker processes.
type Dependencies struct {
	Logger *slog.Logger
	Pool   *pgxpool.Pool
}

// Initialize creates and verifies the shared process dependencies.
func Initialize(ctx context.Context, logConfig config.LogConfig, databaseConfig config.DatabaseConfig) (*Dependencies, error) {
	log, err := platformlogger.New(logConfig, nil)
	if err != nil {
		return nil, fmt.Errorf("initialize logger: %w", err)
	}

	pool, err := database.NewPool(ctx, databaseConfig)
	if err != nil {
		return nil, fmt.Errorf("create database pool: %w", err)
	}

	if err := database.VerifyConnection(ctx, pool); err != nil {
		pool.Close()
		return nil, fmt.Errorf("verify database connection: %w", err)
	}

	return &Dependencies{Logger: log, Pool: pool}, nil
}
