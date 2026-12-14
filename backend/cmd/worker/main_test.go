package main

import (
	"context"
	"strings"
	"testing"

	"github.com/johneliud/file-ingestion-system/backend/internal/app"
)

func TestRunReturnsConfigurationError(t *testing.T) {
	t.Setenv("APP_ENV", "")
	t.Setenv("DATABASE_URL", "")

	err := run(context.Background())
	if err == nil {
		t.Fatal("run() error = nil, want configuration error")
	}
	if !strings.Contains(err.Error(), "load worker configuration") {
		t.Errorf("error = %q, want configuration error", err)
	}
}

func TestRunReportsStartupCancellationAsExpected(t *testing.T) {
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_URL", "postgres://localhost/file_ingestion_test?sslmode=disable")
	// The worker extracts from object storage, so it cannot start without the storage configuration.
	t.Setenv("STORAGE_ENDPOINT", "127.0.0.1:9000")
	t.Setenv("STORAGE_ACCESS_KEY", "minioadmin")
	t.Setenv("STORAGE_SECRET_KEY", "minioadmin")
	t.Setenv("STORAGE_BUCKET", "documents")
	// The worker summarizes extracted content, so it cannot start without the provider configuration.
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter-api-key")
	t.Setenv("OPENROUTER_MODEL", "test-openrouter-model")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := run(ctx)
	if err == nil {
		t.Fatal("run() error = nil, want cancellation error")
	}
	if !app.IsExpectedCancellation(err) {
		t.Errorf("run() error = %v, want expected cancellation", err)
	}
}
