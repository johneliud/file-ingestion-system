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
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

const readinessTimeout = 5 * time.Second

type ReadinessCheck func(ctx context.Context) error

type Server struct {
	server      *http.Server
	logger      *slog.Logger
	stopStreams context.CancelFunc

	mu      sync.RWMutex
	address string
}

// New builds the HTTP server for the API process; auth routes are mounted only when an authenticator is provided, and the document routes only when every document collaborator is.
func New(cfg config.APIConfig, logger *slog.Logger, check ReadinessCheck, authenticator *auth.Authenticator, repository *documents.Repository, jobs *jobs.Repository, store storage.ObjectStorage, summaryRepository *summaries.Repository) *Server {
	streamContext, stopStreams := context.WithCancel(context.Background())
	engine := newEngineWithOptions(engineOptions{streamShutdown: streamContext}, cfg, logger, check, authenticator, repository, jobs, store, summaryRepository)

	return &Server{
		server: &http.Server{
			Addr:              cfg.Address(),
			Handler:           engine,
			ReadHeaderTimeout: cfg.ReadHeaderTimeout,
			IdleTimeout:       cfg.IdleTimeout,
		},
		logger:      logger,
		stopStreams: stopStreams,
	}
}

func (s *Server) addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.address != "" {
		return s.address
	}
	return s.server.Addr
}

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

func (s *Server) Shutdown(ctx context.Context) error {
	if s.stopStreams != nil {
		s.stopStreams()
	}
	if err := s.server.Shutdown(ctx); err != nil {
		shutdownError := fmt.Errorf("shutdown HTTP server: %w", err)
		if closeError := s.server.Close(); closeError != nil {
			return errors.Join(shutdownError, fmt.Errorf("close HTTP server: %w", closeError))
		}
		return shutdownError
	}
	return nil
}

type engineOptions struct {
	streamShutdown         context.Context
	eventPollInterval      time.Duration
	eventHeartbeatInterval time.Duration
}

func newEngine(cfg config.APIConfig, logger *slog.Logger, check ReadinessCheck, authenticator *auth.Authenticator, repository *documents.Repository, jobs *jobs.Repository, store storage.ObjectStorage, summaryRepository *summaries.Repository) *gin.Engine {
	return newEngineWithOptions(engineOptions{}, cfg, logger, check, authenticator, repository, jobs, store, summaryRepository)
}

func newEngineWithOptions(options engineOptions, cfg config.APIConfig, logger *slog.Logger, check ReadinessCheck, authenticator *auth.Authenticator, repository *documents.Repository, jobs *jobs.Repository, store storage.ObjectStorage, summaryRepository *summaries.Repository) *gin.Engine {
	setMode(cfg.Shared.Environment)

	engine := gin.New()
	engine.Use(gin.Recovery())

	engine.GET("/health/live", liveHandler())
	engine.GET("/health/ready", readyHandler(logger, check))

	if authenticator != nil {
		versioned := engine.Group("", apiVersion(), requireCSRFToken(logger, authenticator))
		api := versioned.Group("/auth")
		api.POST("/users", requireOrigin(cfg.Auth.BaseURL), registerHandler(logger, authenticator))
		api.POST("/sessions", requireOrigin(cfg.Auth.BaseURL), loginHandler(logger, authenticator))
		api.DELETE("/sessions/current", logoutHandler(logger, authenticator))
		api.GET("/users/me", requireAuth(authenticator), currentUserHandler())
		api.GET("/csrf", requireAuth(authenticator), csrfTokenHandler(logger, authenticator))

		if repository != nil && jobs != nil && store != nil && summaryRepository != nil {
			dependencies := documentDependencies{
				repository:             repository,
				jobs:                   jobs,
				store:                  store,
				summaries:              summaryRepository,
				maxUploadBytes:         cfg.Storage.MaxUploadBytes,
				streamShutdown:         options.streamShutdown,
				eventPollInterval:      options.eventPollInterval,
				eventHeartbeatInterval: options.eventHeartbeatInterval,
			}
			dependencies.mountDocumentRoutes(versioned, authenticator, logger)
		}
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
