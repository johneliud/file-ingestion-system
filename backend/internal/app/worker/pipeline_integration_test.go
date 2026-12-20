package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/contents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/extraction"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarization"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarizer"
)

const (
	integrationMigrationsDir = "../../../migrations"

	integrationLeaseDuration    = 2 * time.Minute
	integrationRenewalInterval  = time.Minute
	integrationMaxAttempts      = 3
	integrationFirstRetryDelay  = 30 * time.Second
	integrationSecondRetryDelay = 2 * time.Minute

	providerModel = "fake-provider-model"
)

const integrationAnswer = `{"overview":"one overview","key_points":["first point","second point"],` +
	`"important_findings":["first finding"],"conclusions":["first conclusion"],"notable_details":["first detail"]}`

var integrationChunks = []string{"alpha-one", "bravo-two", "charlie-3", "delta-four"}

var (
	providerInputTokens  = int32(11)
	providerOutputTokens = int32(7)
	providerTotalTokens  = int32(18)
)

func integrationEngineBounds() summarizer.Config {
	return summarizer.Config{
		MaxInputTokens:      20,
		MaxOutputTokens:     64,
		CharactersPerToken:  1,
		SystemPromptTokens:  1,
		OutputReserveTokens: 1,
		SafetyMarginTokens:  1,
		SectionOutputTokens: 32,
	}
}

type fakeProvider struct {
	mu sync.Mutex

	failAt int
	err    error

	answer string

	calls int
}

func (p *fakeProvider) Summarize(context.Context, summarization.Request) (summarization.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.calls++
	if p.err != nil && p.calls >= p.failAt {
		return summarization.Result{}, p.err
	}

	answer := p.answer
	if answer == "" {
		answer = integrationAnswer
	}

	return summarization.Result{
		Text:         answer,
		Model:        providerModel,
		InputTokens:  &providerInputTokens,
		OutputTokens: &providerOutputTokens,
		TotalTokens:  &providerTotalTokens,
	}, nil
}

func (p *fakeProvider) recordedCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.calls
}

type integration struct {
	pool       *pgxpool.Pool
	jobs       *jobs.Repository
	summaries  *summaries.Repository
	provider   *fakeProvider
	engine     *fakeEngine
	store      *fakeObjectStore
	pipeline   *pipeline
	userID     uuid.UUID
	documentID uuid.UUID
}

func newIntegration(t *testing.T) *integration {
	t.Helper()

	return newIntegrationWith(t, &fakeEngine{result: extractionResult()}, []byte(testStoredDocument), testLimits())
}

func newIntegrationWith(t *testing.T, extractor extractionEngine, stored []byte, limits extraction.Limits) *integration {
	t.Helper()

	pool := newIntegrationPool(t)
	ctx := context.Background()
	userID := seedIntegrationUser(t, pool)
	documentID := seedIntegrationDocument(t, pool, userID)

	jobRepository, err := jobs.NewRepository(pool, jobs.Options{
		MaxAttempts:      integrationMaxAttempts,
		LeaseDuration:    integrationLeaseDuration,
		FirstRetryDelay:  integrationFirstRetryDelay,
		SecondRetryDelay: integrationSecondRetryDelay,
	})
	if err != nil {
		t.Fatalf("jobs.NewRepository() error = %v", err)
	}

	documentRepository, err := documents.NewRepository(pool)
	if err != nil {
		t.Fatalf("documents.NewRepository() error = %v", err)
	}

	contentRepository, err := contents.NewRepository(pool)
	if err != nil {
		t.Fatalf("contents.NewRepository() error = %v", err)
	}

	summaryRepository, err := summaries.NewRepository(pool)
	if err != nil {
		t.Fatalf("summaries.NewRepository() error = %v", err)
	}

	runRepository, err := summaries.NewRunRepository(pool)
	if err != nil {
		t.Fatalf("summaries.NewRunRepository() error = %v", err)
	}

	logger, err := platformlogger.New(config.LogConfig{Level: "INFO", Format: "text"}, io.Discard)
	if err != nil {
		t.Fatalf("platformlogger.New() error = %v", err)
	}

	provider := &fakeProvider{}
	engine, err := summarizer.NewEngine(provider, runRepository, integrationEngineBounds())
	if err != nil {
		t.Fatalf("summarizer.NewEngine() error = %v", err)
	}

	completion, err := newSummaryCompletion(
		logger,
		pool,
		jobRepository,
		documentRepository,
		summaryRepository,
		runRepository,
		documents.MaxRetainedDocuments,
	)
	if err != nil {
		t.Fatalf("newSummaryCompletion() error = %v", err)
	}

	store := &fakeObjectStore{content: stored}
	processingPipeline, err := newPipeline(logger, jobRepository, documentRepository, contentRepository,
		store, extractor,
		summarizationStage{engine: engine, runs: runRepository, completions: completion},
		limits, testExtractionTimeout, integrationRenewalInterval)
	if err != nil {
		t.Fatalf("newPipeline() error = %v", err)
	}

	subject := &integration{
		pool:       pool,
		jobs:       jobRepository,
		summaries:  summaryRepository,
		provider:   provider,
		engine:     fakeExtractor(extractor),
		store:      store,
		pipeline:   processingPipeline,
		userID:     userID,
		documentID: documentID,
	}

	if err := subject.seedJob(ctx); err != nil {
		t.Fatalf("seed the processing job error = %v", err)
	}

	return subject
}

func fakeExtractor(extractor extractionEngine) *fakeEngine {
	fake, _ := extractor.(*fakeEngine)

	return fake
}

func (i *integration) seedJob(ctx context.Context) error {
	const query = `INSERT INTO processing_jobs (id, document_id, max_attempts, status, attempts, available_at)
		VALUES ($1, $2, $3, 'queued', 0, now())`

	if _, err := i.pool.Exec(ctx, query, uuid.New(), i.documentID, integrationMaxAttempts); err != nil {
		return fmt.Errorf("insert the processing job of document %s: %w", i.documentID, err)
	}

	return nil
}

func (i *integration) claim(t *testing.T) *jobs.Job {
	t.Helper()

	job, err := i.jobs.Claim(context.Background())
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	return job
}

func (i *integration) run(t *testing.T) *jobs.Job {
	t.Helper()

	job := i.claim(t)
	i.pipeline.run(context.Background(), job)

	return job
}

func (i *integration) release(t *testing.T) {
	t.Helper()

	if _, err := i.pool.Exec(context.Background(),
		"UPDATE processing_jobs SET available_at = now() WHERE document_id = $1", i.documentID); err != nil {
		t.Fatalf("release the processing job of document %s error = %v", i.documentID, err)
	}
}

func extractionResult() extraction.Result {
	chunks := make([]extraction.Chunk, 0, len(integrationChunks))
	for _, text := range integrationChunks {
		chunks = append(chunks, extraction.Chunk{Index: len(chunks) + 1, Text: text, CharacterCount: len(text)})
	}

	return extraction.Result{Chunks: chunks}
}

func pdfFixture(t *testing.T, pages ...string) []byte {
	t.Helper()

	const (
		catalogNumber   = 1
		pageTreeNumber  = 2
		fontNumber      = 3
		firstPageNumber = 4
	)

	pageNumbers := make([]int, len(pages))
	total := firstPageNumber
	for index := range pages {
		pageNumbers[index] = total
		total += 2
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
	kids := make([]string, 0, len(pages))
	for _, number := range pageNumbers {
		kids = append(kids, fmt.Sprintf("%d 0 R", number))
	}

	body.WriteString("%PDF-1.7\n")
	write(catalogNumber, fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pageTreeNumber))
	write(pageTreeNumber, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", len(pages), strings.Join(kids, " ")))
	write(fontNumber, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	for index, text := range pages {
		page := pageNumbers[index]
		content := pdfTextStream(text)
		writeStream(page+1, fmt.Sprintf("<< /Length %d >>", len(content)), content)
		write(page, fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] "+
			"/Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", pageTreeNumber, fontNumber, page+1))
	}

	startOfXref := body.Len()
	fmt.Fprintf(&body, "xref\n0 %d\n", total)
	body.WriteString("0000000000 65535 f \n")
	for number := 1; number < total; number++ {
		fmt.Fprintf(&body, "%010d 00000 n \n", offsets[number])
	}
	fmt.Fprintf(&body, "trailer\n<< /Size %d /Root %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", total, catalogNumber, startOfXref)

	return body.Bytes()
}

func pdfTextStream(line string) []byte {
	var content bytes.Buffer
	content.WriteString("BT /F1 12 Tf 72 720 Td\n")
	fmt.Fprintf(&content, "(%s) Tj\n", line)
	content.WriteString("ET\n")

	return content.Bytes()
}

func newIntegrationPool(t *testing.T) *pgxpool.Pool {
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

	name := "worker_summarization_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create the worker summarization test database %s error = %v", name, err)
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
		dropIntegrationDatabase(t, baseURL, name)
	})

	applyIntegrationMigrations(t, pool)

	return pool
}

func dropIntegrationDatabase(t *testing.T, baseURL, name string) {
	t.Helper()

	ctx := context.Background()

	pool, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Errorf("reconnect to drop the test database %s error = %v", name, err)

		return
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx,
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()",
		name); err != nil {
		t.Errorf("terminate the connections to %s error = %v", name, err)
	}
	if _, err := pool.Exec(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Errorf("drop the test database %s error = %v", name, err)
	}
}

func applyIntegrationMigrations(t *testing.T, pool *pgxpool.Pool) {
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
		os.DirFS(integrationMigrationsDir),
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

func seedIntegrationUser(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()

	id := uuid.New()
	if _, err := pool.Exec(context.Background(),
		"INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)",
		id, "worker-summarization-"+id.String()+"@example.com", "argon2id-placeholder-hash"); err != nil {
		t.Fatalf("insert user error = %v", err)
	}

	return id
}

func seedIntegrationDocument(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) uuid.UUID {
	t.Helper()

	id := uuid.New()
	const query = `INSERT INTO documents (id, user_id, original_filename, storage_key, mime_type, file_extension,
			file_size_bytes, sha256, upload_status, processing_status, deletion_status)
		VALUES ($1, $2, $3, $4, 'application/pdf', '.pdf', 2048, $5, 'uploaded', 'pending', 'active')`
	if _, err := pool.Exec(context.Background(), query, id, userID, "report.pdf",
		"users/"+userID.String()+"/"+id.String(), strings.Repeat("a", 64)); err != nil {
		t.Fatalf("insert document error = %v", err)
	}

	return id
}

func (i *integration) documentStatus(t *testing.T) (upload, processing, deletion string, completedAt *time.Time) {
	t.Helper()

	if err := i.pool.QueryRow(context.Background(),
		"SELECT upload_status, processing_status, deletion_status, completed_at FROM documents WHERE id = $1", i.documentID,
	).Scan(&upload, &processing, &deletion, &completedAt); err != nil {
		t.Fatalf("read the lifecycle of document %s error = %v", i.documentID, err)
	}

	return upload, processing, deletion, completedAt
}

type jobRow struct {
	status         string
	attempts       int
	leaseToken     *uuid.UUID
	leaseExpiresAt *time.Time
	lastError      *string
}

func (i *integration) storedJob(t *testing.T) jobRow {
	t.Helper()

	var row jobRow
	if err := i.pool.QueryRow(context.Background(),
		"SELECT status, attempts, lease_token, lease_expires_at, last_error FROM processing_jobs WHERE document_id = $1",
		i.documentID,
	).Scan(&row.status, &row.attempts, &row.leaseToken, &row.leaseExpiresAt, &row.lastError); err != nil {
		t.Fatalf("read the processing job of document %s error = %v", i.documentID, err)
	}

	return row
}

func (i *integration) storedRun(t *testing.T) (status string, completedAt *time.Time, errorMessage *string) {
	t.Helper()

	if err := i.pool.QueryRow(context.Background(),
		"SELECT status, completed_at, error_message FROM summarization_runs WHERE document_id = $1", i.documentID,
	).Scan(&status, &completedAt, &errorMessage); err != nil {
		t.Fatalf("read the summarization run of document %s error = %v", i.documentID, err)
	}

	return status, completedAt, errorMessage
}

func (i *integration) storedSections(t *testing.T) []int {
	t.Helper()

	rows, err := i.pool.Query(context.Background(), `SELECT s.section_index FROM section_summaries s
		JOIN summarization_runs r ON r.id = s.summarization_run_id
		WHERE r.document_id = $1 ORDER BY s.section_index`, i.documentID)
	if err != nil {
		t.Fatalf("read the sections of document %s error = %v", i.documentID, err)
	}
	defer rows.Close()

	var indices []int
	for rows.Next() {
		var index int
		if err := rows.Scan(&index); err != nil {
			t.Fatalf("scan a section of document %s error = %v", i.documentID, err)
		}
		indices = append(indices, index)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the sections of document %s error = %v", i.documentID, err)
	}

	return indices
}

type summaryRow struct {
	provider             string
	model                string
	status               string
	inputTokens          *int32
	outputTokens         *int32
	totalTokens          *int32
	generationDurationMs int64
}

func (i *integration) storedSummary(t *testing.T) *summaryRow {
	t.Helper()

	row := &summaryRow{}
	err := i.pool.QueryRow(context.Background(), `SELECT provider, model, status, input_tokens, output_tokens,
			total_tokens, generation_duration_ms FROM document_summaries WHERE document_id = $1`, i.documentID,
	).Scan(&row.provider, &row.model, &row.status, &row.inputTokens, &row.outputTokens, &row.totalTokens,
		&row.generationDurationMs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the summary of document %s error = %v", i.documentID, err)
	}

	return row
}

func (i *integration) storedChunkCount(t *testing.T) int {
	t.Helper()

	var chunks int
	if err := i.pool.QueryRow(context.Background(),
		"SELECT count(*) FROM document_content_chunks WHERE document_id = $1", i.documentID).Scan(&chunks); err != nil {
		t.Fatalf("count the chunks of document %s error = %v", i.documentID, err)
	}

	return chunks
}

type storedChunk struct {
	index int
	page  *int
	text  string
}

func (i *integration) storedChunks(t *testing.T) []storedChunk {
	t.Helper()

	rows, err := i.pool.Query(context.Background(), `SELECT chunk_index, page_number, text
		FROM document_content_chunks WHERE document_id = $1 ORDER BY chunk_index`, i.documentID)
	if err != nil {
		t.Fatalf("read the chunks of document %s error = %v", i.documentID, err)
	}
	defer rows.Close()

	chunks := make([]storedChunk, 0)
	for rows.Next() {
		chunk := storedChunk{}
		if err := rows.Scan(&chunk.index, &chunk.page, &chunk.text); err != nil {
			t.Fatalf("scan a chunk of document %s error = %v", i.documentID, err)
		}
		chunks = append(chunks, chunk)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the chunks of document %s error = %v", i.documentID, err)
	}

	return chunks
}

func (i *integration) storedSectionIndices(t *testing.T) [][]int32 {
	t.Helper()

	rows, err := i.pool.Query(context.Background(), `SELECT s.source_chunk_indices FROM section_summaries s
		JOIN summarization_runs r ON r.id = s.summarization_run_id
		WHERE r.document_id = $1 ORDER BY s.section_index`, i.documentID)
	if err != nil {
		t.Fatalf("read the stored sections of document %s error = %v", i.documentID, err)
	}
	defer rows.Close()

	indices := make([][]int32, 0)
	for rows.Next() {
		var recorded []int32
		if err := rows.Scan(&recorded); err != nil {
			t.Fatalf("scan a stored section of document %s error = %v", i.documentID, err)
		}
		indices = append(indices, recorded)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the stored sections of document %s error = %v", i.documentID, err)
	}

	return indices
}

func (i *integration) storedSummaryFields(t *testing.T) summaries.StructuredSummary {
	t.Helper()

	var encoded []byte
	if err := i.pool.QueryRow(context.Background(),
		"SELECT summary_jsonb FROM document_summaries WHERE document_id = $1", i.documentID,
	).Scan(&encoded); err != nil {
		t.Fatalf("read the stored summary of document %s error = %v", i.documentID, err)
	}

	var summary summaries.StructuredSummary
	if err := json.Unmarshal(encoded, &summary); err != nil {
		t.Fatalf("decode the stored summary of document %s error = %v", i.documentID, err)
	}

	return summary
}

func (i *integration) markDeleting(t *testing.T) {
	t.Helper()

	if _, err := i.pool.Exec(context.Background(),
		"UPDATE documents SET deletion_status = 'deleting' WHERE id = $1", i.documentID); err != nil {
		t.Fatalf("mark document %s deleting error = %v", i.documentID, err)
	}
}

func (i *integration) moveTheLeaseOn(t *testing.T) {
	t.Helper()

	if _, err := i.pool.Exec(context.Background(),
		"UPDATE processing_jobs SET lease_token = $1 WHERE document_id = $2", uuid.New(), i.documentID); err != nil {
		t.Fatalf("move the lease of document %s on error = %v", i.documentID, err)
	}
}

func (i *integration) seedCompletedDocument(t *testing.T, completedAt time.Time) uuid.UUID {
	t.Helper()

	id := uuid.New()
	const query = `INSERT INTO documents (id, user_id, original_filename, storage_key, mime_type, file_extension,
			file_size_bytes, sha256, upload_status, processing_status, deletion_status, completed_at)
		VALUES ($1, $2, $3, $4, 'text/plain', '.txt', 2048, $5, 'uploaded', 'completed', 'active', $6)`
	if _, err := i.pool.Exec(context.Background(), query, id, i.userID, "older.txt",
		"users/"+i.userID.String()+"/"+id.String(), strings.Repeat("a", 64), completedAt); err != nil {
		t.Fatalf("insert a completed document error = %v", err)
	}

	return id
}

func (i *integration) assertCompleted(t *testing.T, providerCalls int) summaryRow {
	t.Helper()

	upload, processing, deletion, completedAt := i.documentStatus(t)
	if upload != "uploaded" {
		t.Errorf("upload status = %q, want the upload lifecycle left uploaded by the processing transitions", upload)
	}
	if processing != "completed" {
		t.Errorf("processing status = %q, want completed", processing)
	}
	if deletion != "active" {
		t.Errorf("deletion status = %q, want active", deletion)
	}
	if completedAt == nil {
		t.Error("completed_at = nil, want the completion stamped once summarization succeeded")
	}

	if job := i.storedJob(t); job.status != "completed" {
		t.Errorf("job status = %q, want completed", job.status)
	}

	status, runCompletedAt, errorMessage := i.storedRun(t)
	if status != "completed" {
		t.Errorf("summarization run status = %q, want completed", status)
	}
	if runCompletedAt == nil {
		t.Error("summarization run completed_at = nil, want the completion stamped")
	}
	if errorMessage != nil {
		t.Errorf("summarization run error message = %q, want it cleared", *errorMessage)
	}

	row := i.storedSummary(t)
	if row == nil {
		t.Fatal("no summary row was stored, want the validated summary of the document")
	}
	if row.provider != summarization.ProviderName {
		t.Errorf("summary provider = %q, want %q", row.provider, summarization.ProviderName)
	}
	if row.model != providerModel {
		t.Errorf("summary model = %q, want the model the provider reported", row.model)
	}
	if row.status != summaries.StatusCompleted {
		t.Errorf("summary status = %q, want %q", row.status, summaries.StatusCompleted)
	}
	if row.inputTokens == nil || *row.inputTokens != providerInputTokens*int32(providerCalls) {
		t.Errorf("summary input tokens = %v, want the usage the %d calls the engine aggregated", row.inputTokens, providerCalls)
	}
	if row.outputTokens == nil || *row.outputTokens != providerOutputTokens*int32(providerCalls) {
		t.Errorf("summary output tokens = %v, want the usage the %d calls the engine aggregated", row.outputTokens, providerCalls)
	}
	if row.generationDurationMs < 0 {
		t.Errorf("summary generation duration = %d, want a non-negative duration", row.generationDurationMs)
	}

	return *row
}

func (i *integration) cleanupJobs(t *testing.T) []uuid.UUID {
	t.Helper()

	rows, err := i.pool.Query(context.Background(),
		"SELECT document_id FROM document_cleanup_jobs WHERE document_id IN (SELECT id FROM documents WHERE user_id = $1)",
		i.userID)
	if err != nil {
		t.Fatalf("read the cleanup jobs of user %s error = %v", i.userID, err)
	}
	defer rows.Close()

	var documents []uuid.UUID
	for rows.Next() {
		var documentID uuid.UUID
		if err := rows.Scan(&documentID); err != nil {
			t.Fatalf("scan a cleanup job of user %s error = %v", i.userID, err)
		}
		documents = append(documents, documentID)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the cleanup jobs of user %s error = %v", i.userID, err)
	}

	return documents
}

func TestWorkerPassSummarizesTheExtractedDocumentAndCompletesIt(t *testing.T) {
	subject := newIntegration(t)
	subject.run(t)

	subject.assertCompleted(t, 5)

	if want := []int{1, 2, 3, 4}; !sameSections(subject.storedSections(t), want) {
		t.Errorf("stored sections = %v, want the contiguous prefix %v", subject.storedSections(t), want)
	}
	if calls := subject.provider.recordedCalls(); calls != 5 {
		t.Errorf("provider calls = %d, want one call per section and one combination", calls)
	}
	if jobs := subject.cleanupJobs(t); len(jobs) != 0 {
		t.Errorf("cleanup jobs = %v, want none inside the retention limit", jobs)
	}
}

func pdfLimits() extraction.Limits {
	return extraction.Limits{MaxBytes: 1 << 20, MaxPages: testMaxPages}
}

func TestWorkerPassSummarizesAnUploadedPDFThroughTheRealExtractionEngine(t *testing.T) {
	pages := []string{"aaaa", "bbbb", "cccc", "dddd", "eeee"}
	extractor, err := extraction.NewEngine(extraction.NewPDFExtractor())
	if err != nil {
		t.Fatalf("extraction.NewEngine() error = %v", err)
	}
	subject := newIntegrationWith(t, extractor, pdfFixture(t, pages...), pdfLimits())

	subject.run(t)
	subject.assertCompleted(t, 3)

	chunks := subject.storedChunks(t)
	if len(chunks) != len(pages) {
		t.Fatalf("stored chunks = %d, want one per page of the uploaded PDF", len(chunks))
	}
	for index, chunk := range chunks {
		if chunk.index != index+1 {
			t.Errorf("stored chunk index = %d, want %d", chunk.index, index+1)
		}
		if chunk.page == nil || *chunk.page != index+1 {
			t.Errorf("stored chunk %d page = %v, want page %d", index+1, chunk.page, index+1)
		}
		if !strings.Contains(chunk.text, pages[index]) {
			t.Errorf("stored chunk %d text = %q, want the text of page %d", index+1, chunk.text, index+1)
		}
	}

	if want := [][]int32{{1, 2, 3}, {4, 5}}; !sameSectionIndices(subject.storedSectionIndices(t), want) {
		t.Errorf("stored source chunk indices = %v, want %v", subject.storedSectionIndices(t), want)
	}
	if want := []int{1, 2}; !sameSections(subject.storedSections(t), want) {
		t.Errorf("stored sections = %v, want the two contiguous sections %v", subject.storedSections(t), want)
	}

	var wantSummary summaries.StructuredSummary
	if err := json.Unmarshal([]byte(integrationAnswer), &wantSummary); err != nil {
		t.Fatalf("decode the contract answer error = %v", err)
	}
	if got := subject.storedSummaryFields(t); !reflect.DeepEqual(got, wantSummary) {
		t.Errorf("stored summary = %+v, want %+v", got, wantSummary)
	}
}

func TestWorkerPassKeepsThePriorSummaryAndTheExtractedContentAfterARetryableFailure(t *testing.T) {
	subject := newIntegration(t)
	prior := seedPriorSummary(t, subject)
	subject.provider.failAt = 2
	subject.provider.err = fmt.Errorf("openrouter returned status 429: provider rate limit reached: %w (%w)",
		summarization.ErrRateLimited, summarization.ErrRetryable)

	subject.run(t)

	stored := subject.storedSummary(t)
	if stored == nil {
		t.Fatal("summary row = nil, want the prior summary kept")
	}
	if stored.provider != prior.provider || stored.model != prior.model {
		t.Errorf("summary row = (%s, %s), want the prior summary (%s, %s) kept",
			stored.provider, stored.model, prior.provider, prior.model)
	}
	if got := subject.storedSummaryFields(t).Overview; got != "prior overview" {
		t.Errorf("stored overview = %q, want the prior overview kept", got)
	}
	if rows := countRows(t, subject.pool, "document_summaries", subject.documentID); rows != 1 {
		t.Errorf("summary rows = %d, want the one prior row and no partial summary", rows)
	}
	if chunks := subject.storedChunkCount(t); chunks != len(integrationChunks) {
		t.Errorf("stored chunks = %d, want the extracted content kept while the attempt is requeued", chunks)
	}

	status, completedAt, _ := subject.storedRun(t)
	if status != "running" || completedAt != nil {
		t.Errorf("summarization run = (%q, %v), want running with no completion time", status, completedAt)
	}
	if want := []int{1}; !sameSections(subject.storedSections(t), want) {
		t.Errorf("stored sections = %v, want the one finished section kept", subject.storedSections(t))
	}

	job := subject.storedJob(t)
	if job.status != "queued" || job.attempts != 1 {
		t.Errorf("job = (%q, %d), want queued after the first attempt", job.status, job.attempts)
	}
	if job.lastError == nil || !strings.Contains(*job.lastError, "rate limit") {
		t.Errorf("job last error = %v, want the provider failure recorded", job.lastError)
	}
}

func TestWorkerPassRejectsMalformedProviderOutputWithoutStoringASummary(t *testing.T) {
	overLimit := make([]string, 0, 101)
	for index := 1; index <= 101; index++ {
		overLimit = append(overLimit, fmt.Sprintf("point-%d", index))
	}
	overLimitAnswer, err := json.Marshal(map[string]any{
		"overview":           "overview",
		"key_points":         overLimit,
		"important_findings": []string{},
		"conclusions":        []string{},
		"notable_details":    []string{},
	})
	if err != nil {
		t.Fatalf("marshal the over-limit provider answer: %v", err)
	}

	answers := map[string]string{
		"missing fields":      `{"overview":"overview"}`,
		"wrong types":         `{"overview":42,"key_points":"one","important_findings":[],"conclusions":[],"notable_details":[]}`,
		"empty overview":      `{"overview":"   ","key_points":[],"important_findings":[],"conclusions":[],"notable_details":[]}`,
		"an array over limit": string(overLimitAnswer),
	}

	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			subject := newIntegration(t)
			subject.provider.answer = answer

			subject.run(t)

			if rows := countRows(t, subject.pool, "document_summaries", subject.documentID); rows != 0 {
				t.Errorf("summary rows = %d, want none for a provider answer outside the contract", rows)
			}
			if summary := subject.storedSummary(t); summary != nil {
				t.Errorf("summary row = %+v, want none for a provider answer outside the contract", summary)
			}
			if calls := subject.provider.recordedCalls(); calls != len(integrationChunks)+1 {
				t.Errorf("provider calls = %d, want one per section and one combination", calls)
			}
			if chunks := subject.storedChunkCount(t); chunks != len(integrationChunks) {
				t.Errorf("stored chunks = %d, want the extracted content kept", chunks)
			}

			status, _, errorMessage := subject.storedRun(t)
			if status != "failed" {
				t.Errorf("summarization run status = %q, want failed", status)
			}
			if errorMessage == nil || !strings.Contains(*errorMessage, summarizer.ErrInvalidOutput.Error()) {
				t.Errorf("summarization run error message = %v, want the invalid output recorded", errorMessage)
			}
			job := subject.storedJob(t)
			if job.status != "failed" || job.attempts != 1 {
				t.Errorf("job = (%q, %d), want failed on the first attempt", job.status, job.attempts)
			}
			if job.leaseToken != nil || job.leaseExpiresAt != nil {
				t.Errorf("job lease = (%v, %v), want it cleared", job.leaseToken, job.leaseExpiresAt)
			}
			if upload, processing, deletion, completedAt := subject.documentStatus(t); upload != "uploaded" ||
				processing != "failed" || deletion != "active" || completedAt != nil {
				t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, failed, active, NULL)",
					upload, processing, deletion, completedAt)
			}
		})
	}
}

func TestWorkerPassKeepsFiveCompletedDocumentsAndCleansUpTheSixth(t *testing.T) {
	subject := newIntegration(t)
	now := time.Now()
	seeded := make([]uuid.UUID, 0, documents.MaxRetainedDocuments)
	for offset := documents.MaxRetainedDocuments; offset > 0; offset-- {
		seeded = append(seeded, subject.seedCompletedDocument(t, now.Add(-time.Duration(offset)*time.Hour)))
	}

	subject.run(t)
	subject.assertCompleted(t, 5)

	if jobs := subject.cleanupJobs(t); len(jobs) != 1 || jobs[0] != seeded[0] {
		t.Errorf("cleanup jobs = %v, want one for the oldest completed document %s", jobs, seeded[0])
	}

	var deletion string
	if err := subject.pool.QueryRow(context.Background(),
		"SELECT deletion_status FROM documents WHERE id = $1", seeded[0]).Scan(&deletion); err != nil {
		t.Fatalf("read the oldest completed document error = %v", err)
	}
	if deletion != "deleting" {
		t.Errorf("deletion status = %q, want deleting", deletion)
	}
	for _, documentID := range seeded[1:] {
		if err := subject.pool.QueryRow(context.Background(),
			"SELECT deletion_status FROM documents WHERE id = $1", documentID).Scan(&deletion); err != nil {
			t.Fatalf("read a retained document error = %v", err)
		}
		if deletion != "active" {
			t.Errorf("deletion status of a retained document = %q, want active", deletion)
		}
	}
}

func TestWorkerPassResumesTheRunAfterARetryableFailure(t *testing.T) {
	subject := newIntegration(t)
	subject.provider.failAt = 2
	subject.provider.err = fmt.Errorf("openrouter returned status 429: provider rate limit reached: %w (%w)",
		summarization.ErrRateLimited, summarization.ErrRetryable)

	subject.run(t)

	upload, processing, deletion, completedAt := subject.documentStatus(t)
	if upload != "uploaded" || processing != "summarizing" || deletion != "active" {
		t.Errorf("lifecycles = (%q, %q, %q), want (uploaded, summarizing, active) while attempts remain", upload, processing, deletion)
	}
	if completedAt != nil {
		t.Error("completed_at is set, want the document kept uncompleted while no summary is stored")
	}
	if chunks := subject.storedChunkCount(t); chunks != len(integrationChunks) {
		t.Errorf("stored chunks = %d, want the extraction content kept while the attempt is requeued", chunks)
	}

	job := subject.storedJob(t)
	if job.status != "queued" {
		t.Errorf("job status = %q, want queued for the next attempt", job.status)
	}
	if job.attempts != 1 {
		t.Errorf("job attempts = %d, want the failed attempt kept", job.attempts)
	}
	if job.lastError == nil || !strings.Contains(*job.lastError, "rate limit") {
		t.Errorf("job last error = %v, want the provider failure recorded", job.lastError)
	}
	status, completedAt, _ := subject.storedRun(t)
	if status != "running" {
		t.Errorf("summarization run status = %q, want running for a resume", status)
	}
	if completedAt != nil {
		t.Error("summarization run completed_at is set, want it kept NULL until a successful completion")
	}
	if want := []int{1}; !sameSections(subject.storedSections(t), want) {
		t.Errorf("stored sections = %v, want the one finished section kept", subject.storedSections(t))
	}
	if summary := subject.storedSummary(t); summary != nil {
		t.Errorf("summary row = %+v, want none for a failed attempt", summary)
	}

	subject.release(t)
	subject.provider.mu.Lock()
	subject.provider.err = nil
	subject.provider.failAt = 0
	subject.provider.mu.Unlock()
	subject.run(t)

	subject.assertCompleted(t, 4)
	if want := []int{1, 2, 3, 4}; !sameSections(subject.storedSections(t), want) {
		t.Errorf("stored sections after the resume = %v, want the contiguous prefix %v", subject.storedSections(t), want)
	}
	if calls := subject.provider.recordedCalls(); calls != 6 {
		t.Errorf("provider calls = %d, want the resumed attempt to reuse the stored section", calls)
	}
}

func TestWorkerPassSettlesAPermanentFailureOnTheFirstAttempt(t *testing.T) {
	permanentCauses := []struct {
		name    string
		wrap    func(error) error
		seeded  func(t *testing.T, subject *integration)
		runRows int
		chunks  int
	}{
		{name: "provider rejected the credentials", wrap: permanentCause(summarization.ErrInvalidCredentials, summarization.ErrPermanent), runRows: 1, chunks: len(integrationChunks)},
		{name: "provider refused the model", wrap: permanentCause(summarization.ErrUnsupportedModel, summarization.ErrPermanent), runRows: 1, chunks: len(integrationChunks)},
		{name: "input over budget", wrap: summarizerCause(summarizer.ErrInputOverBudget), runRows: 1, chunks: len(integrationChunks)},
		{name: "too many sections", wrap: summarizerCause(summarizer.ErrTooManySections), runRows: 1, chunks: len(integrationChunks)},
		{name: "invalid output", wrap: summarizerCause(summarizer.ErrInvalidOutput), runRows: 1, chunks: len(integrationChunks)},
		{name: "content changed", wrap: summarizerCause(summarizer.ErrContentChanged), runRows: 1, chunks: len(integrationChunks)},
		{name: "stale sections", wrap: summarizerCause(summarizer.ErrStaleSections), runRows: 1, chunks: len(integrationChunks)},
		{
			name:    "empty content",
			wrap:    summarizerCause(summarizer.ErrEmptyContent),
			runRows: 0,
			chunks:  0,
			seeded: func(t *testing.T, subject *integration) {
				t.Helper()

				subject.engine.result = extraction.Result{}
			},
		},
	}

	for _, testCase := range permanentCauses {
		t.Run(testCase.name, func(t *testing.T) {
			subject := newIntegration(t)
			prior := seedPriorSummary(t, subject)
			if testCase.seeded != nil {
				testCase.seeded(t, subject)
			}
			subject.provider.failAt = 1
			subject.provider.err = testCase.wrap(errors.New("the provider refused the call"))

			subject.run(t)

			stored := subject.storedSummary(t)
			if stored == nil {
				t.Fatal("summary row = nil, want the prior summary kept")
			}
			if stored.provider != prior.provider || stored.model != prior.model {
				t.Errorf("summary row = (%s, %s), want the prior summary (%s, %s) kept",
					stored.provider, stored.model, prior.provider, prior.model)
			}
			if rows := countRows(t, subject.pool, "document_summaries", subject.documentID); rows != 1 {
				t.Errorf("summary rows = %d, want the one prior row kept", rows)
			}
			if chunks := subject.storedChunkCount(t); chunks != testCase.chunks {
				t.Errorf("stored chunks = %d, want %d kept", chunks, testCase.chunks)
			}

			job := subject.storedJob(t)
			if job.status != "failed" {
				t.Errorf("job status = %q, want failed on the first attempt", job.status)
			}
			if job.attempts != 1 {
				t.Errorf("job attempts = %d, want the consumed attempt left at 1", job.attempts)
			}
			if job.leaseToken != nil || job.leaseExpiresAt != nil {
				t.Errorf("job lease = (%v, %v), want it cleared", job.leaseToken, job.leaseExpiresAt)
			}
			if job.lastError == nil || *job.lastError == "" {
				t.Error("job last error is empty, want the permanent failure recorded")
			}

			upload, processing, deletion, completedAt := subject.documentStatus(t)
			if upload != "uploaded" || processing != "failed" || deletion != "active" || completedAt != nil {
				t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, failed, active, NULL)",
					upload, processing, deletion, completedAt)
			}
			if runs := countRows(t, subject.pool, "summarization_runs", subject.documentID); runs != testCase.runRows {
				t.Errorf("summarization run rows = %d, want %d", runs, testCase.runRows)
			}
			if testCase.runRows > 0 {
				status, runCompletedAt, errorMessage := subject.storedRun(t)
				if status != "failed" {
					t.Errorf("summarization run status = %q, want failed", status)
				}
				if runCompletedAt != nil {
					t.Error("summarization run completed_at is set, want NULL for a failed run")
				}
				if errorMessage == nil || *errorMessage == "" {
					t.Error("summarization run error message is empty, want the permanent cause recorded")
				}
			}
			if _, err := subject.jobs.Claim(context.Background()); !errors.Is(err, jobs.ErrNoEligibleJob) {
				t.Errorf("Claim() after the permanent failure error = %v, want jobs.ErrNoEligibleJob", err)
			}
		})
	}
}

func TestWorkerPassSettlesTheRunOfTheFirstAttemptFailed(t *testing.T) {
	subject := newIntegration(t)
	subject.provider.failAt = 1
	subject.provider.err = summarizerCause(summarizer.ErrInvalidOutput)(errors.New("the provider answered outside the contract"))

	subject.run(t)

	status, _, errorMessage := subject.storedRun(t)
	if status != "failed" {
		t.Errorf("summarization run status = %q, want failed", status)
	}
	if errorMessage == nil || !strings.Contains(*errorMessage, summarizer.ErrInvalidOutput.Error()) {
		t.Errorf("summarization run error message = %v, want the permanent cause recorded", errorMessage)
	}
	job := subject.storedJob(t)
	if job.status != "failed" {
		t.Errorf("job status = %q, want failed on the first attempt", job.status)
	}
	if job.attempts != 1 {
		t.Errorf("job attempts = %d, want the consumed attempt left at 1", job.attempts)
	}
	if job.leaseToken != nil || job.leaseExpiresAt != nil {
		t.Errorf("job lease = (%v, %v), want it cleared", job.leaseToken, job.leaseExpiresAt)
	}
	if upload, processing, deletion, completedAt := subject.documentStatus(t); upload != "uploaded" ||
		processing != "failed" || deletion != "active" || completedAt != nil {
		t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, failed, active, NULL)",
			upload, processing, deletion, completedAt)
	}
	if _, err := subject.jobs.Claim(context.Background()); !errors.Is(err, jobs.ErrNoEligibleJob) {
		t.Errorf("Claim() after the permanent failure error = %v, want jobs.ErrNoEligibleJob", err)
	}
}

func TestWorkerPassFailsTheDocumentFromExtractionWhenEveryExtractionFails(t *testing.T) {
	subject := newIntegration(t)
	subject.engine.err = extraction.ErrMalformed

	subject.run(t)

	if upload, processing, deletion, completedAt := subject.documentStatus(t); upload != "uploaded" ||
		processing != "extracting" || deletion != "active" || completedAt != nil {
		t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, extracting, active, NULL)", upload, processing, deletion, completedAt)
	}

	for attempt := 2; attempt <= integrationMaxAttempts; attempt++ {
		subject.release(t)
		subject.run(t)

		if chunks := subject.storedChunkCount(t); chunks != 0 {
			t.Errorf("stored chunks on attempt %d = %d, want none while every extraction fails", attempt, chunks)
		}
	}

	job := subject.storedJob(t)
	if job.status != "failed" {
		t.Errorf("job status = %q, want failed once the attempts ran out", job.status)
	}
	if upload, processing, deletion, completedAt := subject.documentStatus(t); upload != "uploaded" ||
		processing != "failed" || deletion != "active" || completedAt != nil {
		t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, failed, active, NULL)", upload, processing, deletion, completedAt)
	}
	if summary := subject.storedSummary(t); summary != nil {
		t.Errorf("summary row = %+v, want none for a document that was never extracted", summary)
	}
	if runs := countRows(t, subject.pool, "summarization_runs", subject.documentID); runs != 0 {
		t.Errorf("summarization run rows = %d, want none for a document that was never extracted", runs)
	}
}

func TestWorkerPassFailsTheDocumentFromExtractionWhenTheStoredObjectCannotBeRead(t *testing.T) {
	subject := newIntegration(t)
	subject.store.err = errors.New("the object store refused the read")

	subject.run(t)

	if upload, processing, deletion, completedAt := subject.documentStatus(t); upload != "uploaded" ||
		processing != "extracting" || deletion != "active" || completedAt != nil {
		t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, extracting, active, NULL)", upload, processing, deletion, completedAt)
	}

	for attempt := 2; attempt <= integrationMaxAttempts; attempt++ {
		subject.release(t)
		subject.run(t)

		if attempt == integrationMaxAttempts {
			continue
		}

		if upload, processing, deletion, completedAt := subject.documentStatus(t); upload != "uploaded" ||
			processing != "extracting" || deletion != "active" || completedAt != nil {
			t.Errorf("lifecycles on attempt %d = (%q, %q, %q, %v), want (uploaded, extracting, active, NULL)",
				attempt, upload, processing, deletion, completedAt)
		}
	}

	if job := subject.storedJob(t); job.status != "failed" {
		t.Errorf("job status = %q, want failed once the attempts ran out", job.status)
	}
	if upload, processing, deletion, completedAt := subject.documentStatus(t); upload != "uploaded" ||
		processing != "failed" || deletion != "active" || completedAt != nil {
		t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, failed, active, NULL)", upload, processing, deletion, completedAt)
	}
}

func TestWorkerPassSummarizesADocumentLeftExtractingWithStoredContent(t *testing.T) {
	subject := newIntegration(t)
	subject.seedLeftoverExtraction(t)

	if upload, processing, _, completedAt := subject.documentStatus(t); upload != "uploaded" ||
		processing != "extracting" || completedAt != nil {
		t.Fatalf("lifecycles = (%q, %q, %v), want (uploaded, extracting, NULL) for the leftover document", upload, processing, completedAt)
	}
	if chunks := subject.storedChunkCount(t); chunks != len(integrationChunks) {
		t.Fatalf("stored chunks = %d, want the %d the earlier extraction stored", chunks, len(integrationChunks))
	}
	if summary := subject.storedSummary(t); summary != nil {
		t.Fatalf("summary row = %+v, want none for a document that never summarized", summary)
	}

	subject.run(t)
	subject.assertCompleted(t, 5)
	if chunks := subject.storedChunkCount(t); chunks != len(integrationChunks) {
		t.Errorf("stored chunks = %d, want the extraction result replaced in place", chunks)
	}
}

func (i *integration) seedLeftoverExtraction(t *testing.T) {
	t.Helper()

	ctx := context.Background()
	if _, err := i.pool.Exec(ctx,
		"UPDATE documents SET processing_status = 'extracting' WHERE id = $1", i.documentID); err != nil {
		t.Fatalf("move document %s into the extracting stage error = %v", i.documentID, err)
	}

	characters := 0
	for _, text := range integrationChunks {
		characters += len(text)
	}
	if _, err := i.pool.Exec(ctx, `INSERT INTO document_contents (document_id, extractor, page_count, chunk_count, character_count)
		VALUES ($1, 'pdf', $2, $3, $4)`, i.documentID, len(integrationChunks), len(integrationChunks), characters); err != nil {
		t.Fatalf("insert the stored extraction result of document %s error = %v", i.documentID, err)
	}

	for index, text := range integrationChunks {
		if _, err := i.pool.Exec(ctx, `INSERT INTO document_content_chunks (document_id, chunk_index, page_number, text, character_count)
			VALUES ($1, $2, NULL, $3, $4)`, i.documentID, index+1, text, len(text)); err != nil {
			t.Fatalf("insert chunk %d of document %s error = %v", index+1, i.documentID, err)
		}
	}
}

func TestWorkerPassCommitsNothingForAWorkerThatLostItsLease(t *testing.T) {
	subject := newIntegration(t)
	job := subject.claim(t)
	subject.moveTheLeaseOn(t)

	subject.pipeline.run(context.Background(), job)

	if summary := subject.storedSummary(t); summary != nil {
		t.Errorf("summary row = %+v, want nothing committed for a stale worker", summary)
	}
	if chunks := subject.storedChunkCount(t); chunks != 0 {
		t.Errorf("stored chunks = %d, want none for a stale worker", chunks)
	}
	if contents := countRows(t, subject.pool, "document_contents", subject.documentID); contents != 0 {
		t.Errorf("document_contents rows = %d, want none for a stale worker", contents)
	}
	upload, processing, deletion, completedAt := subject.documentStatus(t)
	if upload != "uploaded" || processing != "pending" || deletion != "active" || completedAt != nil {
		t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, pending, active, NULL)",
			upload, processing, deletion, completedAt)
	}
	if stored := subject.storedJob(t); stored.status != "running" {
		t.Errorf("job status = %q, want it left to the worker that holds the lease", stored.status)
	}
	if runs := countRows(t, subject.pool, "summarization_runs", subject.documentID); runs != 0 {
		t.Errorf("summarization run rows = %d, want none for a stale worker", runs)
	}
	if calls := subject.provider.recordedCalls(); calls != 0 {
		t.Errorf("provider calls = %d, want no summarization for a stale worker", calls)
	}
}

func TestWorkerPassWritesNothingWhenTheLeaseMovesAfterExtraction(t *testing.T) {
	var subject *integration
	hook := &hookExtractionEngine{
		base: &fakeEngine{result: extractionResult()},
		afterExtract: func() {
			subject.moveTheLeaseOn(t)
		},
	}
	subject = newIntegrationWith(t, hook, []byte(testStoredDocument), testLimits())

	subject.run(t)

	if chunks := subject.storedChunkCount(t); chunks != 0 {
		t.Errorf("stored chunks = %d, want none for a worker whose lease moved on", chunks)
	}
	if contents := countRows(t, subject.pool, "document_contents", subject.documentID); contents != 0 {
		t.Errorf("document_contents rows = %d, want none for a worker whose lease moved on", contents)
	}
	if summaries := countRows(t, subject.pool, "document_summaries", subject.documentID); summaries != 0 {
		t.Errorf("summary rows = %d, want none for a worker whose lease moved on", summaries)
	}
	upload, processing, deletion, completedAt := subject.documentStatus(t)
	if upload != "uploaded" || processing != "extracting" || deletion != "active" || completedAt != nil {
		t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, extracting, active, NULL) left unpersisted",
			upload, processing, deletion, completedAt)
	}
	if calls := subject.provider.recordedCalls(); calls != 0 {
		t.Errorf("provider calls = %d, want no summarization for a worker whose lease moved on", calls)
	}
	if stored := subject.storedJob(t); stored.status != "running" {
		t.Errorf("job status = %q, want it left to the worker that holds the lease", stored.status)
	}
}

func TestWorkerPassWritesNothingWhenTheDocumentEntersDeletionDuringExtraction(t *testing.T) {
	var subject *integration
	hook := &hookExtractionEngine{
		base: &fakeEngine{result: extractionResult()},
		afterExtract: func() {
			subject.markDeleting(t)
		},
	}
	subject = newIntegrationWith(t, hook, []byte(testStoredDocument), testLimits())

	subject.run(t)

	if chunks := subject.storedChunkCount(t); chunks != 0 {
		t.Errorf("stored chunks = %d, want none for a document marked deleting during extraction", chunks)
	}
	if contents := countRows(t, subject.pool, "document_contents", subject.documentID); contents != 0 {
		t.Errorf("document_contents rows = %d, want none for a document marked deleting during extraction", contents)
	}
	if summaries := countRows(t, subject.pool, "document_summaries", subject.documentID); summaries != 0 {
		t.Errorf("summary rows = %d, want none for a document marked deleting during extraction", summaries)
	}
	upload, processing, deletion, completedAt := subject.documentStatus(t)
	if upload != "uploaded" || processing != "extracting" || deletion != "deleting" || completedAt != nil {
		t.Errorf("lifecycles = (%q, %q, %q, %v), want (uploaded, extracting, deleting, NULL) left unpersisted",
			upload, processing, deletion, completedAt)
	}
	if calls := subject.provider.recordedCalls(); calls != 0 {
		t.Errorf("provider calls = %d, want no summarization for a document marked deleting during extraction", calls)
	}
	if stored := subject.storedJob(t); stored.status != "running" {
		t.Errorf("job status = %q, want it left to the recovery pass", stored.status)
	}
}

func TestWorkerPassLeavesADocumentUnderDeletionUnprocessed(t *testing.T) {
	subject := newIntegration(t)
	job := subject.claim(t)
	subject.markDeleting(t)

	subject.pipeline.run(context.Background(), job)

	if chunks := subject.storedChunkCount(t); chunks != 0 {
		t.Errorf("stored chunks = %d, want no extraction content stored for a document under deletion", chunks)
	}
	if contents := countRows(t, subject.pool, "document_contents", subject.documentID); contents != 0 {
		t.Errorf("document_contents rows = %d, want no extraction result stored for a document under deletion", contents)
	}
	if summaries := countRows(t, subject.pool, "document_summaries", subject.documentID); summaries != 0 {
		t.Errorf("summary rows = %d, want none for a document under deletion", summaries)
	}
	if runs := countRows(t, subject.pool, "summarization_runs", subject.documentID); runs != 0 {
		t.Errorf("run rows = %d, want none for a document under deletion", runs)
	}
	upload, processing, deletion, _ := subject.documentStatus(t)
	if upload != "uploaded" || processing != "pending" || deletion != "deleting" {
		t.Errorf("lifecycles = (%q, %q, %q), want the status columns of a deleting document untouched", upload, processing, deletion)
	}
	if stored := subject.storedJob(t); stored.status != "running" {
		t.Errorf("job status = %q, want the job left for the recovery pass", stored.status)
	}
	if calls := subject.provider.recordedCalls(); calls != 0 {
		t.Errorf("provider calls = %d, want no summarization attempt for a document under deletion", calls)
	}
}

func seedPriorSummary(t *testing.T, subject *integration) summaryRow {
	t.Helper()

	prior := summaryRow{provider: "prior-provider", model: "prior-model"}
	if err := subject.summaries.Save(context.Background(), subject.userID, subject.documentID, summaries.SaveParams{
		Summary: summaries.StructuredSummary{
			Overview:          "prior overview",
			KeyPoints:         []string{"prior point"},
			ImportantFindings: []string{"prior finding"},
			Conclusions:       []string{"prior conclusion"},
			NotableDetails:    []string{"prior detail"},
		},
		Provider:             prior.provider,
		Model:                prior.model,
		GenerationDurationMs: 1,
		Status:               summaries.StatusCompleted,
	}); err != nil {
		t.Fatalf("Save() prior summary error = %v", err)
	}

	return prior
}

type hookExtractionEngine struct {
	base         extractionEngine
	afterExtract func()
}

func (e *hookExtractionEngine) Extract(ctx context.Context, extension string, reader io.ReaderAt, size int64,
	limits extraction.Limits,
) (extraction.Result, error) {
	result, err := e.base.Extract(ctx, extension, reader, size, limits)
	if err != nil {
		return extraction.Result{}, err
	}
	if e.afterExtract != nil {
		e.afterExtract()
	}

	return result, nil
}

func permanentCause(sentinels ...error) func(error) error {
	return func(cause error) error {
		wrapped := cause
		for _, sentinel := range sentinels {
			wrapped = fmt.Errorf("%w: %w", wrapped, sentinel)
		}

		return wrapped
	}
}

func summarizerCause(sentinel error) func(error) error {
	return func(cause error) error {
		return fmt.Errorf("summarize the document: %w: %w", cause, sentinel)
	}
}

func sameSectionIndices(got, want [][]int32) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range want {
		if !reflect.DeepEqual(got[index], want[index]) {
			return false
		}
	}

	return true
}

func sameSections(got, want []int) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range want {
		if got[index] != want[index] {
			return false
		}
	}

	return true
}

func countRows(t *testing.T, pool *pgxpool.Pool, table string, documentID uuid.UUID) int {
	t.Helper()

	var rows int
	if err := pool.QueryRow(context.Background(),
		"SELECT count(*) FROM "+table+" WHERE document_id = $1", documentID).Scan(&rows); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0
		}
		t.Fatalf("count the %s rows of document %s error = %v", table, documentID, err)
	}

	return rows
}
