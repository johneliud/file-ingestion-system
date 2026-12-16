package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/johneliud/file-ingestion-system/backend/internal/app/worker"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/contents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

// These tests follow the TEST_DATABASE_URL and STORAGE_* conventions: they run only when both are exported, and skip with a clear message when they are not. Every case gets its own database, so a pass only ever sees the rows it reserved.

const (
	// extractionMigrationsDir is the repository migrations directory, relative to this package.
	extractionMigrationsDir = "../../../migrations"

	// extractionMaxPDFBytes and extractionMaxPages bound the extraction the worker under test runs.
	extractionMaxPDFBytes int64 = 1 << 20
	extractionMaxPages          = 100

	// extractionTimeout bounds one extraction, and extractionRenewalInterval is how often the worker under test renews a lease.
	extractionTimeout         = 30 * time.Second
	extractionRenewalInterval = 30 * time.Second

	// extractionMaxAttempts is the attempt bound the upload writes onto a job.
	extractionMaxAttempts = 3

	// summarizationModel is the model the fake provider answers with, and summarizationStatus the status the stored summary carries.
	summarizationModel  = "test-summarization-model"
	summarizationStatus = "completed"
)

// summarizationAnswer is the structured summary the fake provider answers every call with.
var summarizationAnswer = map[string]any{
	"overview":           "The document reports revenue for two quarters.",
	"key_points":         []string{"Quarter one revenue"},
	"important_findings": []string{"Quarter two revenue"},
	"conclusions":        []string{"Revenue is recorded per quarter."},
	"notable_details":    []string{"Two pages of revenue figures."},
}

// firstPageLine and secondPageLine are the known text the uploaded document carries on each of its pages.
const (
	firstPageLine  = "Quarter one revenue"
	secondPageLine = "Quarter two revenue"
)

func TestWorkerPassExtractsTheUploadedDocumentAndCompletesTheJob(t *testing.T) {
	pool, poolURL := newExtractionTestPool(t)
	store := newDocumentIntegrationStore(t)
	engine := newExtractionTestEngine(t, pool, store)
	contentRepository := newContentRepository(t, pool)
	ctx := context.Background()

	cookie, token := documentTestSession(t, engine)
	recorder := serveDocumentUpload(t, engine, cookie, token, "report.pdf", twoPagePDF(t, firstPageLine, secondPageLine))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	var created documentView
	decodeRegistrationResponse(t, recorder.Body, &created)
	documentID := mustParseUUID(t, created.ID)
	row := documentRowByID(t, pool, documentID)
	cleanupDocumentObject(t, store, row.storageKey)

	workerApplication := newExtractionWorker(t, poolURL)
	if err := workerApplication.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}

	// The stored result is read straight from the tables, so the assertions do not depend on the repository that wrote it.
	assertStoredExtraction(t, pool, contentRepository, documentID, row.userID)

	// Both the extraction and the summarization stage ran, so the document is completed and its completion time is stamped.
	processing, completedAt := documentLifecycle(t, pool, documentID)
	if processing != "completed" {
		t.Errorf("processing status = %q, want completed", processing)
	}
	if completedAt == nil {
		t.Error("completed_at = nil, want the completion stamped once summarization succeeded")
	}

	job := storedProcessingJob(t, pool, documentID)
	if job.status != "completed" {
		t.Errorf("job status = %q, want completed", job.status)
	}
	if job.leaseToken == nil || *job.leaseToken == uuid.Nil {
		t.Errorf("job lease = %v, want the token it completed under kept for diagnostics", job.leaseToken)
	}

	// The summary, the run and its sections are read straight from the tables, so the assertions do not depend on the repositories that wrote them.
	assertStoredSummary(t, pool, documentID, row.userID)
	if rows := countRows(t, pool, "summarization_runs", documentID); rows != 1 {
		t.Errorf("stored run rows = %d, want 1", rows)
	}
	if rows := countRows(t, pool, "document_summaries", documentID); rows != 1 {
		t.Errorf("stored summary rows = %d, want 1", rows)
	}

	// The job already completed, so a second pass claims no job and leaves the stored result unchanged.
	if err := workerApplication.RunOnce(ctx); !errors.Is(err, jobs.ErrNoEligibleJob) {
		t.Errorf("RunOnce() second error = %v, want jobs.ErrNoEligibleJob", err)
	}
	assertStoredExtraction(t, pool, contentRepository, documentID, row.userID)
	assertStoredSummary(t, pool, documentID, row.userID)
	if rows := countRows(t, pool, "document_contents", documentID); rows != 1 {
		t.Errorf("stored result rows = %d, want 1 after a second pass", rows)
	}
	if rows := countRows(t, pool, "document_summaries", documentID); rows != 1 {
		t.Errorf("stored summary rows = %d, want 1 after a second pass", rows)
	}
}

// assertStoredSummary checks the stored summary of a document against the answer the fake provider gave.
func assertStoredSummary(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID, userID string) {
	t.Helper()

	ctx := context.Background()
	owner, err := uuid.Parse(userID)
	if err != nil {
		t.Fatalf("uuid.Parse(%q) error = %v", userID, err)
	}

	var (
		provider             string
		model                string
		status               string
		inputTokens          *int32
		outputTokens         *int32
		generationDurationMs int64
		summaryJSON          []byte
	)
	if err := pool.QueryRow(ctx, `SELECT provider, model, status, input_tokens, output_tokens, generation_duration_ms, summary_jsonb
		FROM document_summaries WHERE document_id = $1`, documentID).Scan(
		&provider, &model, &status, &inputTokens, &outputTokens, &generationDurationMs, &summaryJSON); err != nil {
		t.Fatalf("read the stored summary of document %s error = %v", documentID, err)
	}
	if provider != "openrouter" {
		t.Errorf("summary provider = %q, want openrouter", provider)
	}
	if model != summarizationModel {
		t.Errorf("summary model = %q, want %q", model, summarizationModel)
	}
	if status != summarizationStatus {
		t.Errorf("summary status = %q, want %q", status, summarizationStatus)
	}
	if inputTokens == nil || *inputTokens <= 0 {
		t.Errorf("summary input tokens = %v, want the usage the fake provider reported", inputTokens)
	}
	if outputTokens == nil || *outputTokens <= 0 {
		t.Errorf("summary output tokens = %v, want the usage the fake provider reported", outputTokens)
	}
	if generationDurationMs < 0 {
		t.Errorf("summary generation duration = %d, want a non-negative duration", generationDurationMs)
	}

	var decoded map[string]any
	if err := json.Unmarshal(summaryJSON, &decoded); err != nil {
		t.Fatalf("decode the stored summary of document %s error = %v", documentID, err)
	}
	for _, field := range []string{"overview", "key_points", "important_findings", "conclusions", "notable_details"} {
		if _, present := decoded[field]; !present {
			t.Errorf("stored summary field %q is missing, want every field present", field)
		}
	}

	var runStatus string
	var runCompletedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT status, completed_at FROM summarization_runs WHERE document_id = $1`,
		documentID).Scan(&runStatus, &runCompletedAt); err != nil {
		t.Fatalf("read the summarization run of document %s error = %v", documentID, err)
	}
	if runStatus != "completed" {
		t.Errorf("summarization run status = %q, want completed", runStatus)
	}
	if runCompletedAt == nil {
		t.Error("summarization run completed_at = nil, want the completion stamped")
	}

	// The owner reads the summary back through the repository, so the stored row answers the read path too.
	repository := newSummaryRepository(t, pool)
	summary, err := repository.Read(ctx, owner, documentID)
	if err != nil {
		t.Fatalf("Read() summary error = %v", err)
	}
	if summary.Summary.Overview != summarizationAnswer["overview"] {
		t.Errorf("Read() overview = %q, want the answer the fake provider gave", summary.Summary.Overview)
	}
}

// newSummaryRepository builds the document summary repository the stored summaries are read with.
func newSummaryRepository(t *testing.T, pool *pgxpool.Pool) *summaries.Repository {
	t.Helper()

	repository, err := summaries.NewRepository(pool)
	if err != nil {
		t.Fatalf("summaries.NewRepository() error = %v", err)
	}

	return repository
}

func TestWorkerPassLeavesADocumentUnderDeletionUnclaimed(t *testing.T) {
	pool, poolURL := newExtractionTestPool(t)
	store := newDocumentIntegrationStore(t)
	engine := newExtractionTestEngine(t, pool, store)
	ctx := context.Background()

	cookie, token := documentTestSession(t, engine)
	recorder := serveDocumentUpload(t, engine, cookie, token, "deleting.pdf", twoPagePDF(t, firstPageLine, secondPageLine))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	var created documentView
	decodeRegistrationResponse(t, recorder.Body, &created)
	documentID := mustParseUUID(t, created.ID)
	row := documentRowByID(t, pool, documentID)
	cleanupDocumentObject(t, store, row.storageKey)
	markDocumentDeleting(t, pool, documentID)

	workerApplication := newExtractionWorker(t, poolURL)
	if err := workerApplication.RunOnce(ctx); !errors.Is(err, jobs.ErrNoEligibleJob) {
		t.Errorf("RunOnce() error = %v, want no eligible job for a document under deletion", err)
	}

	if rows := countRows(t, pool, "document_contents", documentID); rows != 0 {
		t.Errorf("stored result rows = %d, want none for a document under deletion", rows)
	}
	if stored := storedProcessingJob(t, pool, documentID); stored.status != "queued" {
		t.Errorf("job status = %q, want the job left queued for the recovery pass", stored.status)
	}
	if processing, _ := documentLifecycle(t, pool, documentID); processing != "pending" {
		t.Errorf("processing status = %q, want the status columns of a deleting document untouched", processing)
	}
}

func TestWorkerPassExhaustsTheAttemptsOfAMalformedDocument(t *testing.T) {
	pool, poolURL := newExtractionTestPool(t)
	store := newDocumentIntegrationStore(t)
	engine := newExtractionTestEngine(t, pool, store)
	ctx := context.Background()

	cookie, token := documentTestSession(t, engine)
	// The upload flow accepts the document, because its bytes carry the PDF structure the streaming check looks for.
	recorder := serveDocumentUpload(t, engine, cookie, token, "malformed.pdf", pdfUpload())
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	var created documentView
	decodeRegistrationResponse(t, recorder.Body, &created)
	documentID := mustParseUUID(t, created.ID)
	row := documentRowByID(t, pool, documentID)
	cleanupDocumentObject(t, store, row.storageKey)

	workerApplication := newExtractionWorker(t, poolURL)
	for attempt := 1; attempt <= extractionMaxAttempts; attempt++ {
		if err := workerApplication.RunOnce(ctx); err != nil {
			t.Fatalf("RunOnce() on attempt %d error = %v", attempt, err)
		}

		stored := storedProcessingJob(t, pool, documentID)
		if attempt < extractionMaxAttempts {
			if stored.status != "queued" {
				t.Fatalf("job status on attempt %d = %q, want the failure requeued", attempt, stored.status)
			}
			if stored.attempts != attempt {
				t.Errorf("job attempts on attempt %d = %d, want the failed attempt kept", attempt, stored.attempts)
			}
			if stored.lastError == nil || strings.TrimSpace(*stored.lastError) == "" {
				t.Errorf("job last error on attempt %d is empty, want the failure recorded", attempt)
			}
			releaseProcessingJob(t, pool, documentID)

			continue
		}

		if stored.status != "failed" {
			t.Errorf("job status after the last attempt = %q, want failed", stored.status)
		}
		if stored.lastError == nil || !strings.Contains(*stored.lastError, "malformed") {
			t.Errorf("job last error = %v, want the malformed document reported", stored.lastError)
		}
	}

	processing, _ := documentLifecycle(t, pool, documentID)
	if processing != "failed" {
		t.Errorf("processing status = %q, want failed once the attempts ran out", processing)
	}
	if rows := countRows(t, pool, "document_contents", documentID); rows != 0 {
		t.Errorf("stored result rows = %d, want none for a malformed document", rows)
	}
	// The stored object stays untouched, so a later recovery pass can read it again.
	if !objectStored(t, store, row.storageKey) {
		t.Error("the object of the malformed document was removed, want it kept")
	}
}

// newExtractionTestEngine builds the upload endpoint over the pool and store of one case.
func newExtractionTestEngine(t *testing.T, pool *pgxpool.Pool, store storage.ObjectStorage) *gin.Engine {
	t.Helper()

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

	repository, err := documents.NewRepository(pool)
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

	cfg := testConfig(t)
	cfg.Storage = config.StorageConfig{MaxUploadBytes: integrationMaxUploadBytes}

	return newEngine(cfg, testLogger(t), func(ctx context.Context) error { return nil }, authenticator, repository, jobRepository, store, summaryRepository)
}

// newExtractionWorker builds the worker application that runs one pass over the same database the upload endpoint wrote to.
func newExtractionWorker(t *testing.T, poolURL string) *worker.Application {
	t.Helper()

	cfg := documentStoreConfiguration(t)
	cfg.MaxUploadBytes = extractionMaxPDFBytes

	application, err := worker.New(context.Background(), config.WorkerConfig{
		Shared: config.SharedConfig{
			Environment: "test",
			Log:         config.LogConfig{Level: "INFO", Format: "text"},
			Jobs: config.JobsConfig{
				MaxAttempts:          extractionMaxAttempts,
				LeaseDuration:        2 * time.Minute,
				LeaseRenewalInterval: extractionRenewalInterval,
				FirstRetryDelay:      30 * time.Second,
				SecondRetryDelay:     2 * time.Minute,
			},
			Database: config.DatabaseConfig{URL: poolURL},
		},
		Storage:       cfg,
		Extraction:    config.ExtractionConfig{Timeout: extractionTimeout, MaxPDFBytes: extractionMaxPDFBytes, MaxPages: extractionMaxPages},
		Summarization: summarizationConfiguration(t),
		Concurrency:   1,
	})
	if err != nil {
		t.Fatalf("worker.New() error = %v", err)
	}
	t.Cleanup(application.Close)

	return application
}

// summarizationConfiguration answers the provider settings the worker under test summarizes with, pointed at a fake provider that answers with one structured summary.
func summarizationConfiguration(t *testing.T) config.OpenRouterConfig {
	t.Helper()

	return config.OpenRouterConfig{
		APIKey:          "test-openrouter-api-key",
		BaseURL:         fakeSummarizationProvider(t).URL,
		Model:           summarizationModel,
		Timeout:         extractionTimeout,
		MaxInputTokens:  100000,
		MaxOutputTokens: 2048,
	}
}

// fakeSummarizationProvider serves the OpenRouter chat completions contract the provider adapter reads, so the worker under test never reaches the network.
func fakeSummarizationProvider(t *testing.T) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		answer, err := json.Marshal(summarizationAnswer)
		if err != nil {
			t.Errorf("encode the provider answer error = %v", err)

			return
		}

		body, err := json.Marshal(map[string]any{
			"model": summarizationModel,
			"choices": []map[string]any{
				{"message": map[string]any{"content": string(answer)}},
			},
			"usage": map[string]any{"prompt_tokens": 11, "completion_tokens": 7, "total_tokens": 18},
		})
		if err != nil {
			t.Errorf("encode the provider response error = %v", err)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(body); err != nil {
			t.Errorf("write the provider response error = %v", err)
		}
	}))
	t.Cleanup(server.Close)

	return server
}

// assertStoredExtraction checks the stored result of a document against the ordered chunks and page numbers its pages carry.
func assertStoredExtraction(t *testing.T, pool *pgxpool.Pool, repository *contents.Repository, documentID uuid.UUID, userID string) {
	t.Helper()

	ctx := context.Background()
	owner, err := uuid.Parse(userID)
	if err != nil {
		t.Fatalf("uuid.Parse(%q) error = %v", userID, err)
	}

	result, err := repository.Read(ctx, owner, documentID)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if result.Extractor != "pdf" {
		t.Errorf("Read() extractor = %q, want pdf", result.Extractor)
	}
	if result.PageCount != 2 || result.ChunkCount != 2 {
		t.Errorf("Read() counts = (pages %d, chunks %d), want (2, 2)", result.PageCount, result.ChunkCount)
	}
	wantLines := []string{firstPageLine, secondPageLine}
	if len(result.Chunks) != len(wantLines) {
		t.Fatalf("Read() chunks = %d, want %d", len(result.Chunks), len(wantLines))
	}
	for position, wantLine := range wantLines {
		chunk := result.Chunks[position]
		if chunk.Index != position+1 {
			t.Errorf("chunk at position %d index = %d, want %d", position, chunk.Index, position+1)
		}
		if chunk.PageNumber == nil || *chunk.PageNumber != position+1 {
			t.Errorf("chunk at position %d page number = %v, want %d", position, chunk.PageNumber, position+1)
		}
		if !strings.Contains(chunk.Text, wantLine) {
			t.Errorf("chunk at position %d text = %q, want it to carry %q", position, chunk.Text, wantLine)
		}
		if chunk.CharacterCount <= 0 {
			t.Errorf("chunk at position %d character count = %d, want the extracted text counted", position, chunk.CharacterCount)
		}
	}

	// The chunk rows are read straight from the table, so the stored order is confirmed independently of the read query.
	rows, err := pool.Query(ctx, `SELECT chunk_index, page_number, text FROM document_content_chunks
		WHERE document_id = $1 ORDER BY chunk_index`, documentID)
	if err != nil {
		t.Fatalf("query the stored chunks error = %v", err)
	}
	defer rows.Close()

	var stored []contents.Chunk
	for rows.Next() {
		var chunk contents.Chunk
		if err := rows.Scan(&chunk.Index, &chunk.PageNumber, &chunk.Text); err != nil {
			t.Fatalf("scan a stored chunk error = %v", err)
		}
		stored = append(stored, chunk)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored chunks error = %v", err)
	}
	if len(stored) != len(wantLines) {
		t.Fatalf("stored chunk rows = %d, want %d", len(stored), len(wantLines))
	}
	for position, wantLine := range wantLines {
		if stored[position].Index != position+1 {
			t.Errorf("stored chunk %d index = %d, want %d", position, stored[position].Index, position+1)
		}
		if stored[position].PageNumber == nil || *stored[position].PageNumber != position+1 {
			t.Errorf("stored chunk %d page number = %v, want %d", position, stored[position].PageNumber, position+1)
		}
		if !strings.Contains(stored[position].Text, wantLine) {
			t.Errorf("stored chunk %d text = %q, want it to carry %q", position, stored[position].Text, wantLine)
		}
	}
}

// processingJobRow is one processing_jobs row, read straight from the table.
type processingJobRow struct {
	status      string
	attempts    int
	maxAttempts int
	leaseToken  *uuid.UUID
	lastError   *string
}

// storedProcessingJob reads the processing job row of a document.
func storedProcessingJob(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) processingJobRow {
	t.Helper()

	var job processingJobRow
	if err := pool.QueryRow(
		context.Background(),
		`SELECT status, attempts, max_attempts, lease_token, last_error FROM processing_jobs WHERE document_id = $1`,
		documentID,
	).Scan(&job.status, &job.attempts, &job.maxAttempts, &job.leaseToken, &job.lastError); err != nil {
		t.Fatalf("read the processing job of document %s error = %v", documentID, err)
	}

	return job
}

// releaseProcessingJob moves a requeued job to the head of the queue, so a case does not wait out the retry delay.
func releaseProcessingJob(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"UPDATE processing_jobs SET available_at = now() WHERE document_id = $1",
		documentID,
	); err != nil {
		t.Fatalf("release the processing job of document %s error = %v", documentID, err)
	}
}

// markDocumentDeleting moves a row into the deletion lifecycle the way a deletion request does.
func markDocumentDeleting(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"UPDATE documents SET deletion_status = 'deleting' WHERE id = $1",
		documentID,
	); err != nil {
		t.Fatalf("mark document %s deleting error = %v", documentID, err)
	}
}

// documentLifecycle reads the processing lifecycle columns of a document straight from the table.
func documentLifecycle(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) (string, *time.Time) {
	t.Helper()

	var (
		processing  string
		completedAt *time.Time
	)
	if err := pool.QueryRow(
		context.Background(),
		"SELECT processing_status, completed_at FROM documents WHERE id = $1",
		documentID,
	).Scan(&processing, &completedAt); err != nil {
		t.Fatalf("read the lifecycles of document %s error = %v", documentID, err)
	}

	return processing, completedAt
}

// countRows counts the rows of one table that belong to a document.
func countRows(t *testing.T, pool *pgxpool.Pool, table string, documentID uuid.UUID) int {
	t.Helper()

	// The table name comes from this file alone, and the document id stays a parameter.
	var rows int
	if err := pool.QueryRow(
		context.Background(),
		"SELECT count(*) FROM "+table+" WHERE document_id = $1",
		documentID,
	).Scan(&rows); err != nil {
		t.Fatalf("count the %s rows of document %s error = %v", table, documentID, err)
	}

	return rows
}

// newContentRepository builds the extraction content repository the stored results are read with.
func newContentRepository(t *testing.T, pool *pgxpool.Pool) *contents.Repository {
	t.Helper()

	repository, err := contents.NewRepository(pool)
	if err != nil {
		t.Fatalf("contents.NewRepository() error = %v", err)
	}

	return repository
}

// newExtractionTestPool creates a dedicated database on the test server, applies the repository migrations to it, and drops it afterwards; it also answers the URL the worker process connects with.
func newExtractionTestPool(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()

	baseURL := os.Getenv("TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	ctx := context.Background()

	adminPool, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Fatalf("pgxpool.New() for database creation error = %v", err)
	}
	defer adminPool.Close()

	name := "extraction_pipeline_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	// PostgreSQL cannot parameterize DDL, and the name is generated in-process from a UUID, never user input.
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create the extraction pipeline test database %s error = %v", name, err)
	}

	poolConfig, err := pgxpool.ParseConfig(baseURL)
	if err != nil {
		t.Fatalf("parse the test database configuration error = %v", err)
	}
	poolConfig.ConnConfig.Database = name

	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatalf("create the pool for %s error = %v", name, err)
	}

	t.Cleanup(func() {
		pool.Close()
		dropExtractionTestDatabase(t, baseURL, name)
	})

	applyExtractionMigrations(t, pool)

	return pool, databaseURL(t, baseURL, name)
}

// databaseURL answers the URL of one scratch database on the test server, written from its name rather than from the parsed configuration, so the worker process connects to the database the upload endpoint wrote to.
func databaseURL(t *testing.T, baseURL, name string) string {
	t.Helper()

	parsed, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("parse the test database URL error = %v", err)
	}
	parsed.Path = "/" + name

	return parsed.String()
}

// dropExtractionTestDatabase removes the scratch database a test created, terminating any connection still attached to it.
func dropExtractionTestDatabase(t *testing.T, baseURL, name string) {
	t.Helper()

	ctx := context.Background()

	pool, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Errorf("reconnect to drop the test database %s error = %v", name, err)
		return
	}
	defer pool.Close()

	if _, err := pool.Exec(
		ctx,
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()",
		name,
	); err != nil {
		t.Errorf("terminate the connections to %s error = %v", name, err)
	}
	// PostgreSQL cannot parameterize DDL, and the name is generated in-process from a UUID, never user input.
	if _, err := pool.Exec(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Errorf("drop the test database %s error = %v", name, err)
	}
}

// applyExtractionMigrations brings the scratch database to the latest repository migration.
func applyExtractionMigrations(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the migration database handle error = %v", err)
		}
	})

	provider, err := goose.NewProvider(
		goose.DialectPostgres,
		db,
		os.DirFS(extractionMigrationsDir),
		goose.WithLogger(goose.NopLogger()),
	)
	if err != nil {
		t.Fatalf("goose.NewProvider() error = %v", err)
	}
	t.Cleanup(func() {
		if err := provider.Close(); err != nil {
			t.Errorf("close the migration provider error = %v", err)
		}
	})

	if _, err := provider.Up(context.Background()); err != nil {
		t.Fatalf("apply migrations error = %v", err)
	}
}

// twoPagePDF builds a PDF that shows one known line of text on each of its pages, so the extraction the worker performs reads the lines back in page order.
func twoPagePDF(t *testing.T, lines ...string) []byte {
	t.Helper()

	const (
		catalogNumber   = 1
		pageTreeNumber  = 2
		fontNumber      = 3
		firstPageNumber = 4
	)

	pageNumbers := make([]int, len(lines))
	total := firstPageNumber
	for index := range lines {
		pageNumbers[index] = total
		total += 2 // the content stream object follows its page object
	}

	var body bytes.Buffer
	offsets := make([]int, total)
	write := func(number int, dictionary string) {
		offsets[number] = body.Len()
		fmt.Fprintf(&body, "%d 0 obj\n%s\nendobj\n", number, dictionary)
	}
	writeStream := func(number int, dictionary string, content []byte) {
		offsets[number] = body.Len()
		fmt.Fprintf(&body, "%d 0 obj\n%sstream\n", number, dictionary)
		body.Write(content)
		body.WriteString("\nendstream\nendobj\n")
	}
	body.WriteString("%PDF-1.7\n")
	write(catalogNumber, fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pageTreeNumber))
	write(pageTreeNumber, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", len(lines), pageReferences(pageNumbers)))
	write(fontNumber, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")

	for index, line := range lines {
		page := pageNumbers[index]
		content := textContent(line)
		writeStream(page+1, fmt.Sprintf("<< /Length %d >>", len(content)), content)
		write(page, fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>",
			pageTreeNumber, fontNumber, page+1))
	}

	startOfXref := body.Len()
	// A bytes.Buffer takes every byte a write offers, so the formatted writes below ignore the errors they report.
	_, _ = fmt.Fprintf(&body, "xref\n0 %d\n", total)
	body.WriteString("0000000000 65535 f \n")
	for number := 1; number < total; number++ {
		_, _ = fmt.Fprintf(&body, "%010d 00000 n \n", offsets[number])
	}
	_, _ = fmt.Fprintf(&body, "trailer\n<< /Size %d /Root %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", total, catalogNumber, startOfXref)

	return body.Bytes()
}

// pageReferences lists the page objects the page tree inherits, in page order.
func pageReferences(pageNumbers []int) string {
	references := make([]string, len(pageNumbers))
	for index, number := range pageNumbers {
		references[index] = fmt.Sprintf("%d 0 R", number)
	}

	return strings.Join(references, " ")
}

// textContent wraps a line in a content stream that shows it, which the plain-text reader returns with the newline the text operator emits.
func textContent(line string) []byte {
	var content bytes.Buffer
	content.WriteString("BT /F1 12 Tf 72 720 Td\n")
	fmt.Fprintf(&content, "(%s) Tj\n", line)
	content.WriteString("ET\n")

	return content.Bytes()
}
