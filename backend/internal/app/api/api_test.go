package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

func TestNew(t *testing.T) {
	t.Run("rejects invalid shutdown timeout", func(t *testing.T) {
		_, err := New(context.Background(), config.APIConfig{}, stubServerFactory)
		if err == nil {
			t.Fatal("New() error = nil, want error")
		}
	})

	t.Run("rejects a missing server factory", func(t *testing.T) {
		_, err := New(context.Background(), config.APIConfig{ShutdownTimeout: time.Second}, nil)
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
		}, stubServerFactory)
		if err == nil {
			t.Fatal("New() error = nil, want error")
		}
	})
}

func TestRunStopsAfterCancellation(t *testing.T) {
	started := make(chan struct{})
	closed := make(chan struct{})
	writer := &notifyWriter{notify: started}
	server := newStubServer()
	app := newTestApplication(t, writer, server, func() { close(closed) })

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

	if !server.wasShutdown() {
		t.Fatal("HTTP server was not shut down")
	}

	select {
	case <-closed:
	default:
		t.Fatal("database pool was not closed during shutdown")
	}
}

func TestShutdownClosesThePoolAfterTheHTTPServer(t *testing.T) {
	var order []string
	server := newStubServer()
	server.onShutdown = func(ctx context.Context) error {
		order = append(order, "http")
		return nil
	}
	app := newTestApplication(t, io.Discard, server, func() {
		order = append(order, "pool")
	})

	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}

	if len(order) != 2 || order[0] != "http" || order[1] != "pool" {
		t.Errorf("shutdown order = %v, want [http pool]", order)
	}
}

func TestAuthIsExposedAndClosedBeforeThePool(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://localhost/file_ingestion_test?sslmode=disable")
	if err != nil {
		t.Fatalf("pgxpool.New() error = %v", err)
	}
	t.Cleanup(pool.Close)

	authenticator, err := auth.New(config.AuthConfig{
		Secret: "0123456789abcdef0123456789abcdef",
	}, pool)
	if err != nil {
		t.Fatalf("auth.New() error = %v", err)
	}

	var order []string
	server := newStubServer()
	app := newTestApplication(t, io.Discard, server, func() {
		order = append(order, "pool")
	})
	app.auth = authenticator
	app.closeAuth = func() error {
		order = append(order, "auth")
		return authenticator.Close()
	}

	if app.Auth() != authenticator {
		t.Fatal("Auth() did not return the initialized authenticator")
	}

	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}

	if len(order) != 2 || order[0] != "auth" || order[1] != "pool" {
		t.Errorf("shutdown order = %v, want [auth pool]", order)
	}
}

func TestRunReturnsServerError(t *testing.T) {
	closed := make(chan struct{})
	server := newStubServer()
	server.runError = errors.New("listen on 127.0.0.1:8080: address already in use")
	app := newTestApplication(t, io.Discard, server, func() { close(closed) })

	err := app.Run(context.Background())
	if err == nil {
		t.Fatal("Run() error = nil, want server error")
	}
	if !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("Run() error = %v, want server error", err)
	}

	select {
	case <-closed:
	default:
		t.Fatal("database pool was not closed after the server failed")
	}
}

func TestRunReportsServerErrorThatRacedWithCancellation(t *testing.T) {
	server := newStubServer()
	server.runErrorAfterStop = errors.New("serve HTTP: unexpected accept failure")
	app := newTestApplication(t, io.Discard, server, func() {})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := app.Run(ctx)
	if err == nil {
		t.Fatal("Run() error = nil, want server error")
	}
	if !strings.Contains(err.Error(), "unexpected accept failure") {
		t.Errorf("Run() error = %v, want server error", err)
	}
}

func TestShutdownClosesThePoolAfterTheHTTPDeadline(t *testing.T) {
	poolClosed := make(chan struct{})
	server := newStubServer()
	server.onShutdown = func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	app := newTestApplication(t, io.Discard, server, func() { close(poolClosed) })
	app.shutdownTimeout = 20 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if err := app.Shutdown(ctx); err == nil {
		t.Fatal("Shutdown() error = nil, want deadline error")
	}

	select {
	case <-poolClosed:
	case <-time.After(time.Second):
		t.Fatal("database pool was not closed after the HTTP shutdown deadline")
	}
}

func TestRunReportsServerThatDidNotStop(t *testing.T) {
	server := newStubServer()
	server.keepRunning = true
	t.Cleanup(func() { close(server.release) })
	app := newTestApplication(t, io.Discard, server, func() {})
	app.shutdownTimeout = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := app.Run(ctx)
	if err == nil {
		t.Fatal("Run() error = nil, want server error")
	}
	if !strings.Contains(err.Error(), "HTTP server did not stop before the shutdown deadline") {
		t.Errorf("Run() error = %v, want server error", err)
	}
}

func TestShutdownHonorsDeadline(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	server := newStubServer()
	server.onShutdown = func(ctx context.Context) error {
		select {
		case <-release:
			close(finished)
			return nil
		case <-ctx.Done():
			close(finished)
			return ctx.Err()
		}
	}
	app := newTestApplication(t, io.Discard, server, func() {})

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
		t.Fatal("server shutdown did not finish after release")
	}
}

func TestRunReturnsDeadlineErrorWhenPoolClosureIsBlocked(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	server := newStubServer()
	app := newTestApplication(t, io.Discard, server, func() {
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

func TestAbandonInitializationClosesBothHandles(t *testing.T) {
	closed := make([]string, 0, 2)
	authError := errors.New("close authenticator database handle: the handle is already closed")
	poolError := errors.New("close database pool: the pool is already closed")

	err := abandonInitialization(func() error {
		closed = append(closed, "auth")
		return authError
	}, func() error {
		closed = append(closed, "pool")
		return poolError
	})

	if !errors.Is(err, authError) {
		t.Errorf("abandonInitialization() error = %v, want the authenticator close error", err)
	}
	if !errors.Is(err, poolError) {
		t.Errorf("abandonInitialization() error = %v, want the pool close error", err)
	}
	if len(closed) != 2 || closed[0] != "auth" || closed[1] != "pool" {
		t.Errorf("closed handles = %v, want [auth pool]", closed)
	}
}

func newTestApplication(t *testing.T, writer io.Writer, server Server, closePool func()) *Application {
	t.Helper()

	log, err := platformlogger.New(config.LogConfig{Level: "INFO", Format: "text"}, writer)
	if err != nil {
		t.Fatalf("logger.New() error = %v", err)
	}
	return &Application{
		logger:          log,
		server:          server,
		closePool:       closePool,
		shutdownTimeout: time.Second,
	}
}

func stubServerFactory(cfg config.APIConfig, logger *slog.Logger, check func(ctx context.Context) error, authenticator *auth.Authenticator, repository *documents.Repository, jobs *jobs.Repository, store storage.ObjectStorage, summaryRepository *summaries.Repository) Server {
	return newStubServer()
}

type stubServer struct {
	runError          error
	runErrorAfterStop error
	onShutdown        func(ctx context.Context) error
	keepRunning       bool
	stop              chan struct{}
	release           chan struct{}
	shutdownOnce      sync.Once
	shutdownMu        sync.Mutex
	shutdownHit       bool
}

func newStubServer() *stubServer {
	return &stubServer{stop: make(chan struct{}), release: make(chan struct{})}
}

func (s *stubServer) Run() error {
	if s.runError != nil {
		return s.runError
	}

	select {
	case <-s.stop:
		return s.runErrorAfterStop
	case <-s.release:
		return nil
	}
}

func (s *stubServer) Shutdown(ctx context.Context) error {
	s.shutdownMu.Lock()
	s.shutdownHit = true
	s.shutdownMu.Unlock()

	var err error
	if s.onShutdown != nil {
		err = s.onShutdown(ctx)
	}

	if !s.keepRunning {
		s.shutdownOnce.Do(func() { close(s.stop) })
	}
	return err
}

func (s *stubServer) wasShutdown() bool {
	s.shutdownMu.Lock()
	defer s.shutdownMu.Unlock()
	return s.shutdownHit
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
