package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"syscall"

	"github.com/johneliud/file-ingestion-system/backend/internal/app"
	appworker "github.com/johneliud/file-ingestion-system/backend/internal/app/worker"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

func main() {
	ctx, stop := app.SignalContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		if app.IsExpectedCancellation(err) {
			slog.Info("worker process terminated during startup")
			return
		}
		slog.Error("worker process failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg, err := config.LoadWorker()
	if err != nil {
		return fmt.Errorf("load worker configuration: %w", err)
	}

	application, err := appworker.New(ctx, cfg)
	if err != nil {
		return fmt.Errorf("initialize worker application: %w", err)
	}

	application.Logger().Info("starting worker process")
	if err := application.Run(ctx); err != nil {
		return fmt.Errorf("run worker application: %w", err)
	}

	return nil
}
