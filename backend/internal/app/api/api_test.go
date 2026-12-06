package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
)

func TestNew(t *testing.T) {
	t.Run("rejects invalid shutdown timeout", func(t *testing.T) {
		_, err := New(context.Background(), config.APIConfig{})
		if err == nil {
			t.Fatal("New() error = nil, want error")
		}
	})

	t.Run("returns initialization error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := New(ctx, config.APIConfig{
			Shared: config.SharedConfig{
				Log: config.LogConfig{Level: "INFO", Format: "text"},
				Database: config.DatabaseConfig{
					URL: "postgres://localhost/file_ingestion_test?sslmode=disable",
				},
			},
			ShutdownTimeout: time.Second,
		})
		if err == nil {
			t.Fatal("New() error = nil, want error")
		}
	})
}

func TestRunStopsAfterCancellation(t *testing.T) {
	started := make(chan struct{})
	closed := make(chan struct{})
	writer := &notifyWriter{notify: started}
	app := newTestApplication(t, writer, func() { close(closed) })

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

	select {
	case <-closed:
	default:
		t.Fatal("database pool was not closed during shutdown")
	}
}

func TestShutdownHonorsDeadline(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	app := newTestApplication(t, io.Discard, func() {
		<-release
		close(finished)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	result := make(chan error, 1)
	go func() {
		result <- app.Shutdown(ctx)
	}()

	select {
	case err := <-result:
		if err == nil {
			t.Fatal("Shutdown() error = nil, want deadline error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Shutdown() error = %v, want deadline exceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown() did not return before the deadline")
	}

	close(release)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("pool closure did not finish after release")
	}
}

func TestRunReturnsDeadlineErrorWhenPoolClosureIsBlocked(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	app := newTestApplication(t, io.Discard, func() {
		<-release
		close(finished)
	})
	app.shutdownTimeout = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result := make(chan error, 1)
	go func() {
		result <- app.Run(ctx)
	}()

	select {
	case err := <-result:
		if err == nil {
			t.Fatal("Run() error = nil, want deadline error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Run() error = %v, want deadline exceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run() did not return before the shutdown deadline")
	}

	close(release)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("pool closure did not finish after release")
	}
}

func newTestApplication(t *testing.T, writer io.Writer, closePool func()) *Application {
	t.Helper()

	log, err := platformlogger.New(config.LogConfig{Level: "INFO", Format: "text"}, writer)
	if err != nil {
		t.Fatalf("logger.New() error = %v", err)
	}
	return &Application{
		logger:          log,
		closePool:       closePool,
		shutdownTimeout: time.Second,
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
	if strings.Contains(string(p), "API application started") {
		w.once.Do(func() { close(w.notify) })
	}
	return len(p), nil
}

func (w *notifyWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}
