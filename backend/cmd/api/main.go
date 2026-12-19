package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"syscall"

	"github.com/johneliud/file-ingestion-system/backend/internal/app"
	appapi "github.com/johneliud/file-ingestion-system/backend/internal/app/api"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
	httptransport "github.com/johneliud/file-ingestion-system/backend/internal/transport/http"
)

func main() {
	ctx, stop := app.SignalContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		if app.IsExpectedCancellation(err) {
			slog.Info("API process terminated during startup")
			return
		}
		slog.Error("API process failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg, err := config.LoadAPI()
	if err != nil {
		return fmt.Errorf("load API configuration: %w", err)
	}

	application, err := appapi.New(ctx, cfg, newHTTPServer)
	if err != nil {
		return fmt.Errorf("initialize API application: %w", err)
	}

	application.Logger().Info("starting API process", "address", cfg.Address())
	if err := application.Run(ctx); err != nil {
		return fmt.Errorf("run API application: %w", err)
	}

	return nil
}

func newHTTPServer(cfg config.APIConfig, logger *slog.Logger, check func(ctx context.Context) error, authenticator *auth.Authenticator, repository *documents.Repository, jobs *jobs.Repository, store storage.ObjectStorage, summaryRepository *summaries.Repository) appapi.Server {
	return httptransport.New(cfg, logger, check, authenticator, repository, jobs, store, summaryRepository)
}
