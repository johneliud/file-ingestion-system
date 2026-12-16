package http

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
)

func TestLiveEndpoint(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error {
		t.Error("readiness check must not be called by the liveness endpoint")
		return nil
	})

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/health/live", nil)
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got := recorder.Body.String(); got != `{"status":"alive"}` {
		t.Errorf("body = %q, want %q", got, `{"status":"alive"}`)
	}
}

func TestReadyEndpoint(t *testing.T) {
	t.Run("reports ready when the database is reachable", func(t *testing.T) {
		engine := newTestEngine(t, func(ctx context.Context) error {
			return nil
		})

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/health/ready", nil)
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
		}
		if got := recorder.Body.String(); got != `{"status":"ready"}` {
			t.Errorf("body = %q, want %q", got, `{"status":"ready"}`)
		}
	})

	t.Run("reports not ready without exposing internal errors", func(t *testing.T) {
		engine := newTestEngine(t, func(ctx context.Context) error {
			return errors.New("verify database connectivity: connection refused")
		})

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/health/ready", nil)
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
		}
		body := recorder.Body.String()
		if body != `{"status":"not ready"}` {
			t.Errorf("body = %q, want %q", body, `{"status":"not ready"}`)
		}
		if strings.Contains(body, "connection refused") {
			t.Errorf("body = %q, must not expose internal errors", body)
		}
	})
}

func TestHealthEndpointsRequireNoAPIVersionHeader(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error {
		return nil
	})

	for _, path := range []string{"/health/live", "/health/ready"} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Errorf("%s status = %d, want %d", path, recorder.Code, http.StatusOK)
		}
	}
}

func TestServerSettings(t *testing.T) {
	cfg := testConfig(t)
	server := newTestServer(t, cfg, func(ctx context.Context) error { return nil })

	if server.server.Addr != cfg.Address() {
		t.Errorf("Addr = %q, want %q", server.server.Addr, cfg.Address())
	}
	if server.server.ReadHeaderTimeout != cfg.ReadHeaderTimeout {
		t.Errorf("ReadHeaderTimeout = %s, want %s", server.server.ReadHeaderTimeout, cfg.ReadHeaderTimeout)
	}
	if server.server.IdleTimeout != cfg.IdleTimeout {
		t.Errorf("IdleTimeout = %s, want %s", server.server.IdleTimeout, cfg.IdleTimeout)
	}
	if server.server.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %s, want 0", server.server.ReadTimeout)
	}
	if server.server.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %s, want 0", server.server.WriteTimeout)
	}
}

func TestServerServesAndShutsDownGracefully(t *testing.T) {
	cfg := testConfig(t)
	cfg.Host = "127.0.0.1"
	cfg.Port = 0

	server := newTestServer(t, cfg, func(ctx context.Context) error { return nil })

	runResult := make(chan error, 1)
	go func() {
		runResult <- server.Run()
	}()

	address := waitForAddress(t, server, cfg.Address())

	response, err := http.Get("http://" + address + "/health/live")
	if err != nil {
		t.Fatalf("http.Get() error = %v", err)
	}
	// The status assertion below needs only the response head, so a body close failure cannot change the test outcome.
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}

	select {
	case err := <-runResult:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop after shutdown")
	}
}

func TestServerForceClosesConnectionsAfterDeadline(t *testing.T) {
	cfg := testConfig(t)
	cfg.Host = "127.0.0.1"
	cfg.Port = 0

	server := newTestServer(t, cfg, func(ctx context.Context) error { return nil })

	release := make(chan struct{})
	started := make(chan struct{})
	engine, ok := server.server.Handler.(*gin.Engine)
	if !ok {
		t.Fatal("server handler is not a Gin engine")
	}
	engine.GET("/test/blocking", func(c *gin.Context) {
		close(started)
		<-release
		c.Status(http.StatusOK)
	})

	runResult := make(chan error, 1)
	go func() {
		runResult <- server.Run()
	}()

	address := waitForAddress(t, server, cfg.Address())

	requestResult := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + address + "/test/blocking")
		if err == nil {
			_ = response.Body.Close()
		}
		requestResult <- err
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking request did not reach the handler")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := server.Shutdown(ctx)
	if err == nil {
		t.Fatal("Shutdown() error = nil, want deadline error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown() error = %v, want deadline exceeded", err)
	}

	select {
	case err := <-requestResult:
		if err == nil {
			t.Fatal("in-flight request was not aborted after the deadline")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight request was not aborted after the deadline")
	}

	close(release)

	select {
	case err := <-runResult:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop after shutdown")
	}
}

func TestSetMode(t *testing.T) {
	previous := gin.Mode()
	t.Cleanup(func() { gin.SetMode(previous) })

	setMode("production")
	if gin.Mode() != gin.ReleaseMode {
		t.Errorf("mode = %q, want %q", gin.Mode(), gin.ReleaseMode)
	}

	setMode("local")
	if gin.Mode() != gin.DebugMode {
		t.Errorf("mode = %q, want %q", gin.Mode(), gin.DebugMode)
	}
}

func newTestServer(t *testing.T, cfg config.APIConfig, check func(ctx context.Context) error) *Server {
	t.Helper()

	previous := gin.Mode()
	t.Cleanup(func() { gin.SetMode(previous) })

	return New(cfg, testLogger(t), check, nil, nil, nil, nil, nil)
}

func newTestEngine(t *testing.T, check func(ctx context.Context) error) *gin.Engine {
	t.Helper()

	previous := gin.Mode()
	t.Cleanup(func() { gin.SetMode(previous) })

	return newEngine(testConfig(t), testLogger(t), check, nil, nil, nil, nil, nil)
}

func testConfig(t *testing.T) config.APIConfig {
	t.Helper()

	return config.APIConfig{
		Shared: config.SharedConfig{
			// Production mode keeps Gin quiet so the tests do not depend on global debug output.
			Environment: "production",
			Log:         config.LogConfig{Level: "INFO", Format: "text"},
		},
		// The base URL is the allowed Origin of a pre-session request, so it matches the authenticator built in the test engines.
		Auth: config.AuthConfig{
			Secret:  registrationTestSecret,
			BaseURL: testAuthBaseURL,
		},
		Host:              "127.0.0.1",
		Port:              8080,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ShutdownTimeout:   30 * time.Second,
	}
}

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()

	logger, err := platformlogger.New(config.LogConfig{Level: "INFO", Format: "text"}, io.Discard)
	if err != nil {
		t.Fatalf("logger.New() error = %v", err)
	}
	return logger
}

func waitForAddress(t *testing.T, server *Server, configured string) string {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		address := server.addr()
		if address != configured {
			return address
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server did not bind an address")
	return ""
}
