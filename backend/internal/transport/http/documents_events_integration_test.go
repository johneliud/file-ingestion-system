package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

type eventIntegrationDependencies struct {
	pool               *pgxpool.Pool
	authenticator      *auth.Authenticator
	documentRepository *documents.Repository
	jobRepository      *jobs.Repository
	summaryRepository  *summaries.Repository
}

func TestDocumentEventsEndpointRequiresAuthenticationAndTheAPIVersion(t *testing.T) {
	dependencies := newEventIntegrationDependencies(t)
	engine := newEventIntegrationEngine(t, dependencies, engineOptions{
		eventPollInterval:      10 * time.Millisecond,
		eventHeartbeatInterval: 20 * time.Millisecond,
	})

	t.Run("an unauthenticated request", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/documents/events", nil)
		request.Header.Set(apiVersionHeader, supportedAPIVersion)
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnauthorized, recorder.Body.String())
		}
		if got, want := recorder.Body.String(), `{"error":"authentication required"}`; got != want {
			t.Errorf("body = %s, want %s", got, want)
		}
	})

	t.Run("a missing API version", func(t *testing.T) {
		_, cookie := registerAndLogin(t, engine, "events.version."+uuid.NewString()+"@example.com")

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/documents/events", nil)
		request.AddCookie(cookie)
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
		}
		if got, want := recorder.Body.String(), `{"error":"missing API version header"}`; got != want {
			t.Errorf("body = %s, want %s", got, want)
		}
	})

	t.Run("an unsupported API version", func(t *testing.T) {
		_, cookie := registerAndLogin(t, engine, "events.version."+uuid.NewString()+"@example.com")

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/documents/events", nil)
		request.AddCookie(cookie)
		request.Header.Set(apiVersionHeader, "2")
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusNotAcceptable {
			t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNotAcceptable, recorder.Body.String())
		}
		if got, want := recorder.Body.String(), `{"error":"unsupported API version"}`; got != want {
			t.Errorf("body = %s, want %s", got, want)
		}
	})
}

func TestDocumentEventsEndpointStreamsPersistedChangesScopedToOwner(t *testing.T) {
	dependencies := newEventIntegrationDependencies(t)
	engine := newEventIntegrationEngine(t, dependencies, engineOptions{
		eventPollInterval:      10 * time.Millisecond,
		eventHeartbeatInterval: 30 * time.Millisecond,
	})

	ownerID, ownerCookie := registerAndLogin(t, engine, "events.owner."+uuid.NewString()+"@example.com")
	otherID, _ := registerAndLogin(t, engine, "events.other."+uuid.NewString()+"@example.com")
	ownerDocument := seedUploadedEventDocument(t, dependencies, mustParseUUID(t, ownerID), "owner.pdf")
	otherDocument := seedUploadedEventDocument(t, dependencies, mustParseUUID(t, otherID), "other.pdf")

	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	response, err := openDocumentEventsRequest(ctx, server.URL, ownerCookie)
	if err != nil {
		t.Fatalf("open document events request error = %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if got := response.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type = %q, want %q", got, "text/event-stream")
	}
	if got := response.Header.Get("Cache-Control"); !strings.Contains(got, "no-cache") {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}

	reader := newSSEReader(t, response.Body)

	updateDocumentProcessingStatus(t, dependencies.pool, ownerDocument.ID, "extracting")
	updateDocumentProcessingStatus(t, dependencies.pool, otherDocument.ID, "completed")

	event, data := readSSEDocumentEvent(t, reader, 3*time.Second)
	if event != documentEventName {
		t.Errorf("event = %q, want %q", event, documentEventName)
	}
	first := decodeDocumentEvent(t, data)
	if first.ID != ownerDocument.ID.String() {
		t.Errorf("event document id = %q, want the owner's %q", first.ID, ownerDocument.ID)
	}
	if first.ID == otherDocument.ID.String() {
		t.Error("event named another user's document")
	}
	if first.ProcessingStatus != "extracting" {
		t.Errorf("processing status = %q, want extracting from persisted state", first.ProcessingStatus)
	}
	if first.ProcessingError != nil {
		t.Errorf("processing error = %+v, want none for an extracting document", first.ProcessingError)
	}
	assertDocumentEventShape(t, data, ownerDocument.StorageKey, otherDocument.StorageKey, otherID, otherDocument.ID.String())

	internalDetail := "openrouter 502: bad gateway for users/" + ownerID + "/" + ownerDocument.ID.String() +
		" with token sk-live-secret; goroutine stack: summarizer.Engine.Summarize"
	recordProcessingFailureDetail(t, dependencies.pool, ownerDocument.ID, internalDetail)
	updateDocumentProcessingStatus(t, dependencies.pool, ownerDocument.ID, "failed")

	event, data = readSSEDocumentEvent(t, reader, 3*time.Second)
	if event != documentEventName {
		t.Errorf("event = %q, want %q", event, documentEventName)
	}
	failed := decodeDocumentEvent(t, data)
	if failed.ID != ownerDocument.ID.String() {
		t.Errorf("event document id = %q, want the owner's %q", failed.ID, ownerDocument.ID)
	}
	if failed.ProcessingStatus != "failed" {
		t.Errorf("processing status = %q, want failed from persisted state", failed.ProcessingStatus)
	}
	if failed.ProcessingError == nil {
		t.Fatal("processing error = nil, want the safe processing failure")
	}
	if failed.ProcessingError.Category != processingFailureCategory {
		t.Errorf("processing error category = %q, want %q", failed.ProcessingError.Category, processingFailureCategory)
	}
	if failed.ProcessingError.Message != processingFailureMessage {
		t.Errorf("processing error message = %q, want %q", failed.ProcessingError.Message, processingFailureMessage)
	}
	assertDocumentEventShape(t, data, internalDetail, ownerDocument.StorageKey, otherDocument.StorageKey,
		otherID, otherDocument.ID.String(), "users/", "last_error", "error_message", "openrouter", "sk-live-secret")
}

func TestDocumentEventsEndpointSendsHeartbeatsWhileIdle(t *testing.T) {
	dependencies := newEventIntegrationDependencies(t)
	engine := newEventIntegrationEngine(t, dependencies, engineOptions{
		eventPollInterval:      10 * time.Millisecond,
		eventHeartbeatInterval: 20 * time.Millisecond,
	})

	_, cookie := registerAndLogin(t, engine, "events.heartbeat."+uuid.NewString()+"@example.com")

	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	response, err := openDocumentEventsRequest(ctx, server.URL, cookie)
	if err != nil {
		t.Fatalf("open document events request error = %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	reader := newSSEReader(t, response.Body)
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case line, ok := <-reader.lines:
			if !ok {
				t.Fatal("event stream closed before a heartbeat arrived")
			}
			if line == ": heartbeat" {
				return
			}
		case <-deadline.C:
			t.Fatal("timed out waiting for a heartbeat comment")
		}
	}
}

func TestDocumentEventsEndpointReleasesConnectionsOnServerShutdown(t *testing.T) {
	dependencies := newEventIntegrationDependencies(t)
	cfg := testConfig(t)
	cfg.Host = "127.0.0.1"
	cfg.Port = 0
	cfg.Storage = config.StorageConfig{MaxUploadBytes: integrationMaxUploadBytes}

	server := New(cfg, testLogger(t), func(context.Context) error { return nil },
		dependencies.authenticator, dependencies.documentRepository, dependencies.jobRepository,
		newFakeStore(integrationMaxUploadBytes), dependencies.summaryRepository)

	runResult := make(chan error, 1)
	go func() {
		runResult <- server.Run()
	}()

	address := waitForAddress(t, server, cfg.Address())

	engine, ok := server.server.Handler.(*gin.Engine)
	if !ok {
		t.Fatal("server handler is not a Gin engine")
	}
	_, cookie := registerAndLogin(t, engine, "events.shutdown."+uuid.NewString()+"@example.com")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	response, err := openDocumentEventsRequest(ctx, "http://"+address, cookie)
	if err != nil {
		t.Fatalf("open document events request error = %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	reader := newSSEReader(t, response.Body)

	shutdownContext, cancelShutdown := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelShutdown()

	if err := server.Shutdown(shutdownContext); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}

	select {
	case err := <-runResult:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop after shutdown")
	}

	waitForStreamEnd(t, reader, 2*time.Second)
}

func newEventIntegrationDependencies(t *testing.T) eventIntegrationDependencies {
	t.Helper()

	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatalf("pgxpool.New() error = %v", err)
	}
	t.Cleanup(pool.Close)

	applyRegistrationMigrations(t, pool)

	if _, err := pool.Exec(context.Background(), "TRUNCATE users, sessions CASCADE"); err != nil {
		t.Fatalf("truncate tables error = %v", err)
	}

	authenticator, err := auth.New(config.AuthConfig{
		Secret:  registrationTestSecret,
		BaseURL: testAuthBaseURL,
	}, pool)
	if err != nil {
		t.Fatalf("auth.New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := authenticator.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	documentRepository, err := documents.NewRepository(pool)
	if err != nil {
		t.Fatalf("documents.NewRepository() error = %v", err)
	}

	jobRepository, err := jobs.NewRepository(pool, integrationJobOptions())
	if err != nil {
		t.Fatalf("jobs.NewRepository() error = %v", err)
	}

	summaryRepository, err := summaries.NewRepository(pool)
	if err != nil {
		t.Fatalf("summaries.NewRepository() error = %v", err)
	}

	return eventIntegrationDependencies{
		pool:               pool,
		authenticator:      authenticator,
		documentRepository: documentRepository,
		jobRepository:      jobRepository,
		summaryRepository:  summaryRepository,
	}
}

func newEventIntegrationEngine(t *testing.T, dependencies eventIntegrationDependencies, options engineOptions) *gin.Engine {
	t.Helper()

	cfg := testConfig(t)
	cfg.Storage = config.StorageConfig{MaxUploadBytes: integrationMaxUploadBytes}

	return newEngineWithOptions(options, cfg, testLogger(t), func(context.Context) error { return nil },
		dependencies.authenticator, dependencies.documentRepository, dependencies.jobRepository,
		newFakeStore(integrationMaxUploadBytes), dependencies.summaryRepository)
}

func seedUploadedEventDocument(t *testing.T, dependencies eventIntegrationDependencies, userID uuid.UUID, filename string) *documents.Document {
	t.Helper()

	ctx := context.Background()
	document, err := dependencies.documentRepository.Reserve(ctx, documents.ReserveParams{
		UserID:           userID,
		OriginalFilename: filename,
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    2048,
	})
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}

	applied, err := dependencies.documentRepository.CompleteUpload(ctx, userID, document.ID, 2048,
		strings.Repeat("b", 64), func(ctx context.Context, tx pgx.Tx) error {
			return dependencies.jobRepository.Enqueue(ctx, tx, document.ID)
		})
	if err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
	if !applied {
		t.Fatal("CompleteUpload() applied = false, want the reserved upload settled")
	}

	uploaded, err := dependencies.documentRepository.GetByID(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}

	return uploaded
}

func updateDocumentProcessingStatus(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID, status string) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"UPDATE documents SET processing_status = $2, updated_at = now() WHERE id = $1",
		documentID, status,
	); err != nil {
		t.Fatalf("update processing status of document %s error = %v", documentID, err)
	}
}

func openDocumentEventsRequest(ctx context.Context, baseURL string, cookie *http.Cookie) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/documents/events", nil)
	if err != nil {
		return nil, err
	}
	if cookie != nil {
		request.AddCookie(cookie)
	}
	request.Header.Set(apiVersionHeader, supportedAPIVersion)

	return (&http.Client{}).Do(request)
}
