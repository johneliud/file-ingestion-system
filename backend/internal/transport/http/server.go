package http

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// readinessTimeout bounds a single readiness check so a slow database cannot
// hold the request open indefinitely.
const readinessTimeout = 5 * time.Second

// ReadinessCheck reports whether a dependency is ready to serve traffic.
type ReadinessCheck func(ctx context.Context) error

// Server serves the API HTTP endpoints.
type Server struct {
	server *http.Server
	logger *slog.Logger

	mu      sync.RWMutex
	address string
}

// New builds the HTTP server for the API process. Auth routes are mounted only
// when an authenticator is provided.
func New(cfg config.APIConfig, logger *slog.Logger, check ReadinessCheck, authenticator *auth.Authenticator) *Server {
	engine := newEngine(cfg, logger, check, authenticator)

	return &Server{
		server: &http.Server{
			Addr:              cfg.Address(),
			Handler:           engine,
			ReadHeaderTimeout: cfg.ReadHeaderTimeout,
			IdleTimeout:       cfg.IdleTimeout,
		},
		logger: logger,
	}
}

// addr returns the address the server listens on. It returns the configured
// address until the server bound its listener.
func (s *Server) addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.address != "" {
		return s.address
	}
	return s.server.Addr
}

// Run serves HTTP requests until the server is shut down. It returns nil when
// the server was stopped by Shutdown.
func (s *Server) Run() error {
	listener, err := net.Listen("tcp", s.server.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.server.Addr, err)
	}

	s.mu.Lock()
	s.address = listener.Addr().String()
	s.mu.Unlock()

	s.logger.Info("HTTP server listening", "address", s.address)

	if err := s.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve HTTP: %w", err)
	}
	return nil
}

// Shutdown stops accepting new connections and waits for in-flight requests to
// finish within the given deadline. Connections still active when the deadline
// expires are closed immediately.
func (s *Server) Shutdown(ctx context.Context) error {
	if err := s.server.Shutdown(ctx); err != nil {
		shutdownError := fmt.Errorf("shutdown HTTP server: %w", err)
		if closeError := s.server.Close(); closeError != nil {
			return errors.Join(shutdownError, fmt.Errorf("close HTTP server: %w", closeError))
		}
		return shutdownError
	}
	return nil
}

func newEngine(cfg config.APIConfig, logger *slog.Logger, check ReadinessCheck, authenticator *auth.Authenticator) *gin.Engine {
	setMode(cfg.Shared.Environment)

	engine := gin.New()
	engine.Use(gin.Recovery())

	engine.GET("/health/live", liveHandler())
	engine.GET("/health/ready", readyHandler(logger, check))

	if authenticator != nil {
		engine.POST("/auth/users", registerHandler(logger, authenticator))
		engine.POST("/auth/sessions", loginHandler(logger, authenticator))
	}

	return engine
}

func setMode(environment string) {
	if strings.EqualFold(environment, "production") {
		gin.SetMode(gin.ReleaseMode)
		return
	}
	gin.SetMode(gin.DebugMode)
}
