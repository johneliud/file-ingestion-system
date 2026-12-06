package worker

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/database"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
)

func TestNew(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := New(ctx, config.WorkerConfig{
		Shared: config.SharedConfig{
			Log: config.LogConfig{Level: "INFO", Format: "text"},
			Database: config.DatabaseConfig{
				URL: "postgres://localhost/file_ingestion_test?sslmode=disable",
			},
		},
	})
	if err == nil {
		t.Fatal("New() error = nil, want error")
	}
}

func TestRunStopsAfterCancellation(t *testing.T) {
	started := make(chan struct{})
	writer := &notifyWriter{notify: started}
	log, err := platformlogger.New(config.LogConfig{Level: "INFO", Format: "text"}, writer)
	if err != nil {
		t.Fatalf("logger.New() error = %v", err)
	}
	pool, err := database.NewPool(context.Background(), config.DatabaseConfig{
		URL: "postgres://localhost/file_ingestion_test?sslmode=disable",
	})
	if err != nil {
		t.Fatalf("database.NewPool() error = %v", err)
	}
	app := &Application{logger: log, pool: pool}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("application did not start")
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("application did not stop after cancellation")
	}

	if err := database.VerifyConnection(context.Background(), pool); err == nil {
		t.Fatal("VerifyConnection() error = nil, want closed pool error")
	}
}

type notifyWriter struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	notify chan struct{}
	once   sync.Once
}

func (w *notifyWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.buffer.Write(p)
	if strings.Contains(string(p), "worker application started") {
		w.once.Do(func() { close(w.notify) })
	}
	return len(p), nil
}

func (w *notifyWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}
