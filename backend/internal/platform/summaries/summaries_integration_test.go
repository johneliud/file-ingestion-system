package summaries

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// integrationMigrationsDir is the repository migrations directory, relative to this package.
const integrationMigrationsDir = "../../../migrations"

// placeholderFileHash is a stand-in for the digest of a stored object.
const placeholderFileHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// rollbackTestLockTimeout bounds an upsert that blocks on a row another transaction holds, so the test fails fast instead of hanging.
const rollbackTestLockTimeout = 250 * time.Millisecond

func TestSaveStoresTheFirstSummaryAndReadsItBack(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "first-save@example.com")
	documentID := seedDocument(t, pool, userID, "first-save.pdf")
	ctx := context.Background()

	params := validSaveParams()
	params.Provider = " openrouter "
	params.Summary = StructuredSummary{
		Overview:          "  quarterly overview ",
		KeyPoints:         []string{" revenue grew ", "", "revenue grew", "costs fell"},
		ImportantFindings: []string{"margin expanded"},
		Conclusions:       []string{},
		NotableDetails:    []string{"one-off gain", "one-off gain"},
	}
	if err := repository.Save(ctx, userID, documentID, params); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	summary, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if summary.DocumentID != documentID {
		t.Errorf("Read() document id = %s, want %s", summary.DocumentID, documentID)
	}
	wantSummary := StructuredSummary{
		Overview:          "quarterly overview",
		KeyPoints:         []string{"revenue grew", "costs fell"},
		ImportantFindings: []string{"margin expanded"},
		Conclusions:       []string{},
		NotableDetails:    []string{"one-off gain"},
	}
	if !reflect.DeepEqual(summary.Summary, wantSummary) {
		t.Errorf("Read() summary = %+v, want %+v", summary.Summary, wantSummary)
	}
	if summary.Summary.Conclusions == nil {
		t.Error("Read() conclusions = nil, want a present empty array")
	}
	if summary.Provider != "openrouter" || summary.Model != "test-model" {
		t.Errorf("Read() provider and model = (%q, %q), want (openrouter, test-model)", summary.Provider, summary.Model)
	}
	if !reflect.DeepEqual(summary.InputTokens, int32Pointer(100)) ||
		!reflect.DeepEqual(summary.OutputTokens, int32Pointer(25)) ||
		!reflect.DeepEqual(summary.TotalTokens, int32Pointer(125)) {
		t.Errorf("Read() tokens = (%v, %v, %v), want (100, 25, 125)",
			summary.InputTokens, summary.OutputTokens, summary.TotalTokens)
	}
	if summary.GenerationDurationMs != 1500 {
		t.Errorf("Read() generation duration = %d, want 1500", summary.GenerationDurationMs)
	}
	if summary.Status != statusCompleted {
		t.Errorf("Read() status = %q, want completed", summary.Status)
	}
	if summary.ErrorMessage != nil {
		t.Errorf("Read() error message = %q, want NULL for a completed summary", *summary.ErrorMessage)
	}
	if summary.CreatedAt.IsZero() || summary.UpdatedAt.IsZero() {
		t.Errorf("Read() timestamps = (%v, %v), want both set", summary.CreatedAt, summary.UpdatedAt)
	}
	if rows := countSummaryRows(t, pool, documentID); rows != 1 {
		t.Errorf("stored summary rows = %d, want 1", rows)
	}
}

func TestSaveOverwritesTheCurrentSummaryOnSuccess(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "overwrite@example.com")
	documentID := seedDocument(t, pool, userID, "overwrite.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, validSaveParams()); err != nil {
		t.Fatalf("Save() first error = %v", err)
	}
	first, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() after the first save error = %v", err)
	}

	replacement := SaveParams{
		Summary: StructuredSummary{
			Overview:          "replacement overview",
			KeyPoints:         []string{"replacement point"},
			ImportantFindings: []string{},
			Conclusions:       []string{"replacement conclusion"},
			NotableDetails:    []string{"replacement detail"},
		},
		Provider:             "other-provider",
		Model:                "other-model",
		GenerationDurationMs: 42,
		Status:               statusCompleted,
	}
	if err := repository.Save(ctx, userID, documentID, replacement); err != nil {
		t.Fatalf("Save() overwrite error = %v", err)
	}

	summary, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() after the overwrite error = %v", err)
	}
	wantSummary := StructuredSummary{
		Overview:          "replacement overview",
		KeyPoints:         []string{"replacement point"},
		ImportantFindings: []string{},
		Conclusions:       []string{"replacement conclusion"},
		NotableDetails:    []string{"replacement detail"},
	}
	if !reflect.DeepEqual(summary.Summary, wantSummary) {
		t.Errorf("Read() summary after the overwrite = %+v, want %+v", summary.Summary, wantSummary)
	}
	if summary.Provider != "other-provider" || summary.Model != "other-model" || summary.GenerationDurationMs != 42 {
		t.Errorf("Read() provider, model and duration after the overwrite = (%q, %q, %d), want (other-provider, other-model, 42)",
			summary.Provider, summary.Model, summary.GenerationDurationMs)
	}
	if summary.InputTokens != nil || summary.OutputTokens != nil || summary.TotalTokens != nil {
		t.Errorf("Read() tokens after the overwrite = (%v, %v, %v), want all NULL",
			summary.InputTokens, summary.OutputTokens, summary.TotalTokens)
	}
	if !summary.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("Read() created at after the overwrite = %v, want the original %v", summary.CreatedAt, first.CreatedAt)
	}
	if summary.UpdatedAt.Before(summary.CreatedAt) {
		t.Errorf("Read() updated at = %v, want it no earlier than created at %v", summary.UpdatedAt, summary.CreatedAt)
	}
	if rows := countSummaryRows(t, pool, documentID); rows != 1 {
		t.Errorf("stored summary rows after the overwrite = %d, want 1", rows)
	}
}

func TestSaveRejectsANonCompletedStatusAndPreservesTheCurrentSummary(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "failed-status@example.com")
	documentID := seedDocument(t, pool, userID, "failed-status.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, validSaveParams()); err != nil {
		t.Fatalf("Save() first error = %v", err)
	}

	for _, status := range []string{"failed", "running", ""} {
		rejected := validSaveParams()
		rejected.Status = status
		rejected.Summary.Overview = "replacement overview"
		if err := repository.Save(ctx, userID, documentID, rejected); err == nil {
			t.Errorf("Save() with status %q error = nil, want a rejection", status)
		}
	}

	summary, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() after the rejected saves error = %v", err)
	}
	if summary.Summary.Overview != "overview" || summary.Status != statusCompleted {
		t.Errorf("Read() after the rejected saves = overview %q, status %q, want the stored completed summary unchanged",
			summary.Summary.Overview, summary.Status)
	}
}

func TestSaveRejectsInvalidSummariesAndPreservesTheCurrentSummary(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "invalid-summary@example.com")
	documentID := seedDocument(t, pool, userID, "invalid-summary.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, validSaveParams()); err != nil {
		t.Fatalf("Save() first error = %v", err)
	}

	invalid := []SaveParams{}
	blankOverview := validSaveParams()
	blankOverview.Summary.Overview = "  "
	invalid = append(invalid, blankOverview)
	nilSlice := validSaveParams()
	nilSlice.Summary.KeyPoints = nil
	invalid = append(invalid, nilSlice)

	for i, params := range invalid {
		if err := repository.Save(ctx, userID, documentID, params); err == nil {
			t.Errorf("Save() with the invalid summary at %d error = nil, want a rejection", i)
		}
	}

	summary, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() after the rejected saves error = %v", err)
	}
	if !reflect.DeepEqual(summary.Summary, validSummary()) {
		t.Errorf("Read() after the rejected saves = %+v, want the stored summary unchanged", summary.Summary)
	}
	if rows := countSummaryRows(t, pool, documentID); rows != 1 {
		t.Errorf("stored summary rows after the rejected saves = %d, want 1", rows)
	}
}

func TestSaveRollsBackWhenTheUpsertFails(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "rollback@example.com")
	documentID := seedDocument(t, pool, userID, "rollback.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, validSaveParams()); err != nil {
		t.Fatalf("Save() first error = %v", err)
	}

	// Another transaction holds the stored summary row, so the upsert blocks on the conflict update and the deadline fails it.
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin locking transaction error = %v", err)
	}
	var locked int
	if err := blocker.QueryRow(ctx, "SELECT 1 FROM document_summaries WHERE document_id = $1 FOR UPDATE", documentID).Scan(&locked); err != nil {
		if rollbackErr := blocker.Rollback(ctx); rollbackErr != nil {
			t.Errorf("roll back locking transaction error = %v", rollbackErr)
		}
		t.Fatalf("lock the stored summary row error = %v", err)
	}

	timeout, cancel := context.WithTimeout(ctx, rollbackTestLockTimeout)
	defer cancel()
	replacement := validSaveParams()
	replacement.Summary.Overview = "replacement overview"
	saveErr := repository.Save(timeout, userID, documentID, replacement)
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("release the stored summary row error = %v", err)
	}
	if saveErr == nil {
		t.Fatal("Save() error = nil, want the blocked upsert to fail")
	}

	summary, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() after the failed save error = %v", err)
	}
	if !reflect.DeepEqual(summary.Summary, validSummary()) {
		t.Errorf("Read() after the failed save = %+v, want the previous summary unchanged", summary.Summary)
	}
}

func TestReadReportsNotFound(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "not-found@example.com")
	otherID := seedUser(t, pool, "not-found-other@example.com")
	documentID := seedDocument(t, pool, userID, "not-found.pdf")
	ctx := context.Background()

	if _, err := repository.Read(ctx, userID, documentID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read() without a stored summary error = %v, want summaries.ErrNotFound", err)
	}
	if _, err := repository.Read(ctx, userID, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read() for an unknown document error = %v, want summaries.ErrNotFound", err)
	}

	if err := repository.Save(ctx, userID, documentID, validSaveParams()); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if _, err := repository.Read(ctx, otherID, documentID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read() for another user error = %v, want summaries.ErrNotFound", err)
	}
}

func TestReadRejectsAStoredInvalidSummary(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "stored-invalid@example.com")
	ctx := context.Background()

	// Rows seeded directly bypass Save, so Read must re-validate instead of returning a summary Save would have rejected.
	invalidPayloads := []struct {
		name     string
		filename string
		payload  string
	}{
		{
			name:     "blank overview",
			filename: "stored-blank-overview.pdf",
			payload:  `{"overview":"  ","key_points":[],"important_findings":[],"conclusions":[],"notable_details":[]}`,
		},
		{
			name:     "null key points",
			filename: "stored-null-key-points.pdf",
			payload:  `{"overview":"overview","key_points":null,"important_findings":[],"conclusions":[],"notable_details":[]}`,
		},
	}
	for _, invalid := range invalidPayloads {
		documentID := seedDocument(t, pool, userID, invalid.filename)
		const insertSQL = `INSERT INTO document_summaries (document_id, summary_jsonb, provider, model, generation_duration_ms, status)
			VALUES ($1, $2, 'openrouter', 'test-model', 100, 'completed')`
		if _, err := pool.Exec(ctx, insertSQL, documentID, []byte(invalid.payload)); err != nil {
			t.Fatalf("seed %s summary error = %v", invalid.name, err)
		}

		summary, err := repository.Read(ctx, userID, documentID)
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("Read() of a stored summary with %s error = %v, want a validation error", invalid.name, err)
		}
		if summary != nil {
			t.Errorf("Read() of a stored summary with %s = %+v, want no summary", invalid.name, summary)
		}
	}
}

func TestSaveScopesToTheOwningUser(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "owner@example.com")
	otherID := seedUser(t, pool, "other@example.com")
	documentID := seedDocument(t, pool, ownerID, "private.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, ownerID, documentID, validSaveParams()); err != nil {
		t.Fatalf("Save() for the owner error = %v", err)
	}
	if err := repository.Save(ctx, otherID, documentID, validSaveParams()); !errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("Save() for another user error = %v, want summaries.ErrDocumentNotFound", err)
	}
	if err := repository.Save(ctx, ownerID, uuid.New(), validSaveParams()); !errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("Save() for an unknown document error = %v, want summaries.ErrDocumentNotFound", err)
	}

	summary, err := repository.Read(ctx, ownerID, documentID)
	if err != nil {
		t.Fatalf("Read() for the owner error = %v", err)
	}
	if !reflect.DeepEqual(summary.Summary, validSummary()) {
		t.Errorf("Read() summary = %+v, want the owner's summary left untouched", summary.Summary)
	}
}

// newTestRepository builds the repository under test over an established pool.
func newTestRepository(t *testing.T, pool *pgxpool.Pool) *Repository {
	t.Helper()

	repository, err := NewRepository(pool)
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}

	return repository
}

// newSummaryTestPool creates a dedicated database on the test server, applies the repository migrations to it, and drops it afterwards.
func newSummaryTestPool(t *testing.T) *pgxpool.Pool {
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

	name := "summary_repository_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	// PostgreSQL cannot parameterize DDL, and the name is generated in-process from a UUID, never user input.
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create summary repository test database %s error = %v", name, err)
	}

	poolConfig, err := pgxpool.ParseConfig(baseURL)
	if err != nil {
		t.Fatalf("parse test database configuration error = %v", err)
	}
	poolConfig.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatalf("create pool for %s error = %v", name, err)
	}

	t.Cleanup(func() {
		pool.Close()
		dropSummaryTestDatabase(t, baseURL, name)
	})

	applySummaryMigrations(t, pool)

	return pool
}

// dropSummaryTestDatabase removes the scratch database a test created, terminating any connection still attached to it.
func dropSummaryTestDatabase(t *testing.T, baseURL, name string) {
	t.Helper()

	ctx := context.Background()

	pool, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Errorf("reconnect to drop test database %s error = %v", name, err)
		return
	}
	defer pool.Close()

	if _, err := pool.Exec(
		ctx,
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()",
		name,
	); err != nil {
		t.Errorf("terminate connections to %s error = %v", name, err)
	}
	// PostgreSQL cannot parameterize DDL, and the name is generated in-process from a UUID, never user input.
	if _, err := pool.Exec(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Errorf("drop test database %s error = %v", name, err)
	}
}

// applySummaryMigrations brings the scratch database to the latest repository migration.
func applySummaryMigrations(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close migration database handle error = %v", err)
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
			t.Errorf("close migration provider error = %v", err)
		}
	})

	if _, err := provider.Up(context.Background()); err != nil {
		t.Fatalf("apply migrations error = %v", err)
	}
}

// seedUser inserts a user the document and summary rows can reference.
func seedUser(t *testing.T, pool *pgxpool.Pool, email string) uuid.UUID {
	t.Helper()

	id := uuid.New()
	if _, err := pool.Exec(
		context.Background(),
		"INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)",
		id, email, "argon2id-placeholder-hash",
	); err != nil {
		t.Fatalf("insert user error = %v", err)
	}

	return id
}

// seedDocument inserts a document row the summary row can reference.
func seedDocument(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, filename string) uuid.UUID {
	t.Helper()

	id := uuid.New()
	const insertSQL = `INSERT INTO documents (id, user_id, original_filename, storage_key, mime_type, file_extension, file_size_bytes, sha256)
		VALUES ($1, $2, $3, $4, 'application/pdf', 'pdf', 2048, $5)`
	if _, err := pool.Exec(context.Background(), insertSQL, id, userID, filename, "summaries/"+filename, placeholderFileHash); err != nil {
		t.Fatalf("insert document error = %v", err)
	}

	return id
}

// countSummaryRows reads the number of stored summary rows of a document, so the assertions do not depend on the repository's own queries.
func countSummaryRows(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) int {
	t.Helper()

	var rows int
	if err := pool.QueryRow(
		context.Background(),
		"SELECT count(*) FROM document_summaries WHERE document_id = $1",
		documentID,
	).Scan(&rows); err != nil {
		t.Fatalf("count summary rows error = %v", err)
	}

	return rows
}
