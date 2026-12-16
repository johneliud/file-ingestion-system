package database

import (
	"context"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// migrationTestMigrationsDir is the repository migrations directory, relative to this package.
const migrationTestMigrationsDir = "../../../migrations"

// Migration versions around the documents.status split: preStatusSplitVersion is the pre-split schema from migrations 00001 and 00002, statusSplitVersion is the version applied by the migration under test.
const (
	preStatusSplitVersion int64 = 2
	statusSplitVersion    int64 = 3
)

// Migration versions around the extraction content reshape: preExtractionContentVersion is the schema produced by migrations 00001 through 00003, extractionContentVersion is the version applied by the migration under test.
const (
	preExtractionContentVersion int64 = 3
	extractionContentVersion    int64 = 4
)

// Migration versions around the summarization tables: preSummarizationVersion is the schema produced by migrations 00001 through 00004, summarizationTablesVersion is the version applied by the migration under test.
const (
	preSummarizationVersion    int64 = 4
	summarizationTablesVersion int64 = 5
)

// documentColumn is the expected information_schema metadata of a column in the table under test.
type documentColumn struct {
	name     string
	dataType string
	length   string
	nullable string
	def      string
}

var (
	// splitStatusColumns is the documents column set defined by database design specification 4.3, with status replaced by the three lifecycle columns.
	splitStatusColumns = []documentColumn{
		{name: "id", dataType: "uuid", length: "", nullable: "NO", def: "gen_random_uuid()"},
		{name: "user_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "original_filename", dataType: "character varying", length: "255", nullable: "NO", def: ""},
		{name: "storage_key", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "mime_type", dataType: "character varying", length: "127", nullable: "NO", def: ""},
		{name: "file_extension", dataType: "character varying", length: "10", nullable: "NO", def: ""},
		{name: "file_size_bytes", dataType: "bigint", length: "", nullable: "NO", def: ""},
		{name: "sha256", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "upload_status", dataType: "character varying", length: "20", nullable: "NO", def: "'uploading'"},
		{name: "processing_status", dataType: "character varying", length: "20", nullable: "NO", def: "'pending'"},
		{name: "deletion_status", dataType: "character varying", length: "20", nullable: "NO", def: "'active'"},
		{name: "completed_at", dataType: "timestamp with time zone", length: "", nullable: "YES", def: ""},
		{name: "created_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
		{name: "updated_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
	}

	// legacyStatusColumns is the documents column set produced by 00001 and 00002.
	legacyStatusColumns = []documentColumn{
		{name: "id", dataType: "uuid", length: "", nullable: "NO", def: "gen_random_uuid()"},
		{name: "user_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "original_filename", dataType: "character varying", length: "255", nullable: "NO", def: ""},
		{name: "storage_key", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "mime_type", dataType: "character varying", length: "127", nullable: "NO", def: ""},
		{name: "file_extension", dataType: "character varying", length: "10", nullable: "NO", def: ""},
		{name: "file_size_bytes", dataType: "bigint", length: "", nullable: "NO", def: ""},
		{name: "sha256", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "status", dataType: "character varying", length: "20", nullable: "NO", def: "'pending'"},
		{name: "completed_at", dataType: "timestamp with time zone", length: "", nullable: "YES", def: ""},
		{name: "created_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
		{name: "updated_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
	}

	// extractionResultColumns is the document_contents column set defined by database design specification 4.4 after migration 00004.
	extractionResultColumns = []documentColumn{
		{name: "document_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "extractor", dataType: "character varying", length: "64", nullable: "NO", def: ""},
		{name: "page_count", dataType: "integer", length: "", nullable: "NO", def: ""},
		{name: "chunk_count", dataType: "integer", length: "", nullable: "NO", def: ""},
		{name: "character_count", dataType: "integer", length: "", nullable: "NO", def: ""},
		{name: "created_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
		{name: "updated_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
	}

	// legacyContentColumns is the document_contents column set produced by 00001 and 00002, before the extraction content reshape.
	legacyContentColumns = []documentColumn{
		{name: "document_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "extracted_text", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "summary", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "source_references", dataType: "jsonb", length: "", nullable: "YES", def: ""},
		{name: "created_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
		{name: "updated_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
	}

	// extractionContentChunkColumns is the document_content_chunks column set defined by database design specification 4.4.
	extractionContentChunkColumns = []documentColumn{
		{name: "id", dataType: "uuid", length: "", nullable: "NO", def: "gen_random_uuid()"},
		{name: "document_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "chunk_index", dataType: "integer", length: "", nullable: "NO", def: ""},
		{name: "page_number", dataType: "integer", length: "", nullable: "YES", def: ""},
		{name: "text", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "character_count", dataType: "integer", length: "", nullable: "NO", def: ""},
		{name: "created_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
	}

	// documentSummaryColumns is the document_summaries column set defined by database design specification 4.7.
	documentSummaryColumns = []documentColumn{
		{name: "document_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "summary_jsonb", dataType: "jsonb", length: "", nullable: "NO", def: ""},
		{name: "provider", dataType: "character varying", length: "64", nullable: "NO", def: ""},
		{name: "model", dataType: "character varying", length: "128", nullable: "NO", def: ""},
		{name: "input_tokens", dataType: "integer", length: "", nullable: "YES", def: ""},
		{name: "output_tokens", dataType: "integer", length: "", nullable: "YES", def: ""},
		{name: "total_tokens", dataType: "integer", length: "", nullable: "YES", def: ""},
		{name: "generation_duration_ms", dataType: "bigint", length: "", nullable: "NO", def: ""},
		{name: "status", dataType: "character varying", length: "20", nullable: "NO", def: ""},
		{name: "error_message", dataType: "text", length: "", nullable: "YES", def: ""},
		{name: "created_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
		{name: "updated_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
	}

	// summarizationRunColumns is the summarization_runs column set defined by database design specification 4.8.
	summarizationRunColumns = []documentColumn{
		{name: "id", dataType: "uuid", length: "", nullable: "NO", def: "gen_random_uuid()"},
		{name: "document_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "processing_job_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "attempt", dataType: "integer", length: "", nullable: "NO", def: ""},
		{name: "status", dataType: "character varying", length: "20", nullable: "NO", def: "'running'"},
		{name: "content_fingerprint", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "started_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
		{name: "completed_at", dataType: "timestamp with time zone", length: "", nullable: "YES", def: ""},
		{name: "error_message", dataType: "text", length: "", nullable: "YES", def: ""},
		{name: "created_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
		{name: "updated_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
	}

	// sectionSummaryColumns is the section_summaries column set defined by database design specification 4.9.
	sectionSummaryColumns = []documentColumn{
		{name: "id", dataType: "uuid", length: "", nullable: "NO", def: "gen_random_uuid()"},
		{name: "summarization_run_id", dataType: "uuid", length: "", nullable: "NO", def: ""},
		{name: "section_index", dataType: "integer", length: "", nullable: "NO", def: ""},
		{name: "source_chunk_indices", dataType: "ARRAY", length: "", nullable: "NO", def: ""},
		{name: "summary_text", dataType: "text", length: "", nullable: "NO", def: ""},
		{name: "input_tokens", dataType: "integer", length: "", nullable: "YES", def: ""},
		{name: "output_tokens", dataType: "integer", length: "", nullable: "YES", def: ""},
		{name: "created_at", dataType: "timestamp with time zone", length: "", nullable: "NO", def: "now()"},
	}
)

// tableKeyConstraint is the expected pg_constraint metadata of a primary key, unique or foreign key constraint.
type tableKeyConstraint struct {
	kind string
	def  string
}

// TestExtractionContentChunksMigration applies and rolls back migration 00004 on an isolated PostgreSQL database, covering database design specification sections 4.4 and 7.
func TestExtractionContentChunksMigration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	harness := newMigrationTestHarness(t, url)

	t.Run("applies the extraction content reshape", func(t *testing.T) {
		applyMigrations(t, harness.provider, extractionContentVersion)
		assertExtractionContentSchema(t, harness.pool)
	})

	t.Run("stores ordered chunks with page numbers", func(t *testing.T) {
		assertOrderedChunks(t, harness.pool)
	})

	t.Run("enforces the documented constraints", func(t *testing.T) {
		assertExtractionContentConstraints(t, harness.pool)
	})

	t.Run("rolls back to the legacy content shape", func(t *testing.T) {
		truncateMigrationTestTables(t, harness.pool)
		rollbackMigrationsTo(t, harness.provider, preExtractionContentVersion)
		assertLegacyContentSchema(t, harness.pool)
		assertLegacyContentAcceptsWrites(t, harness.pool)
	})

	t.Run("reapplies after rollback", func(t *testing.T) {
		truncateMigrationTestTables(t, harness.pool)
		applyMigrations(t, harness.provider, extractionContentVersion)
		assertExtractionContentSchema(t, harness.pool)
	})
}

// TestSummarizationTablesMigration applies and rolls back migration 00005 on an isolated PostgreSQL database, covering database design specification sections 4.7, 4.8, 4.9 and 7.3.
func TestSummarizationTablesMigration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	harness := newMigrationTestHarness(t, url)

	t.Run("applies the summarization tables", func(t *testing.T) {
		applyMigrations(t, harness.provider, summarizationTablesVersion)
		assertSummarizationSchema(t, harness.pool)
	})

	t.Run("enforces the documented constraints", func(t *testing.T) {
		assertSummarizationConstraints(t, harness.pool)
	})

	t.Run("rolls back to the pre-summarization schema", func(t *testing.T) {
		truncateMigrationTestTables(t, harness.pool)
		rollbackMigrationsTo(t, harness.provider, preSummarizationVersion)
		assertSummarizationTablesDropped(t, harness.pool)
	})

	t.Run("reapplies after rollback", func(t *testing.T) {
		truncateMigrationTestTables(t, harness.pool)
		applyMigrations(t, harness.provider, summarizationTablesVersion)
		assertSummarizationSchema(t, harness.pool)
	})
}

// TestDocumentsStatusLifecycleMigration applies and rolls back migration 00003 on an isolated PostgreSQL database, covering database design specification sections 4.3 and 7.1.
func TestDocumentsStatusLifecycleMigration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	harness := newMigrationTestHarness(t, url)

	t.Run("applies the split to a clean database", func(t *testing.T) {
		applyMigrations(t, harness.provider, statusSplitVersion)
		assertSplitDocumentsSchema(t, harness.pool)
	})

	t.Run("rolls back to the legacy status column", func(t *testing.T) {
		rollbackMigrationsTo(t, harness.provider, preStatusSplitVersion)
		assertLegacyDocumentsSchema(t, harness.pool)
	})

	t.Run("backfills the lifecycle columns from the legacy status", func(t *testing.T) {
		seedLegacyDocuments(t, harness.pool)
		applyMigrations(t, harness.provider, statusSplitVersion)
		assertSplitDocumentsSchema(t, harness.pool)
		assertBackfilledLifecycle(t, harness.pool)
		seedDefaultLifecycleDocument(t, harness.pool)
		assertDefaultLifecycleValues(t, harness.pool)
		assertLifecycleCheckConstraints(t, harness.pool)
	})

	t.Run("reconstructs the legacy status on rollback", func(t *testing.T) {
		seedLifecycleOnlyDocuments(t, harness.pool)
		rollbackMigrationsTo(t, harness.provider, preStatusSplitVersion)
		assertLegacyDocumentsSchema(t, harness.pool)
		assertReconstructedStatus(t, harness.pool)
	})
}

// migrationTestHarness bundles the isolated database and its migration provider.
type migrationTestHarness struct {
	pool     *pgxpool.Pool
	provider *goose.Provider
}

// newMigrationTestHarness creates a dedicated database on the test server so the migration state under test cannot collide with the other integration tests, and drops it afterwards.
func newMigrationTestHarness(t *testing.T, baseURL string) *migrationTestHarness {
	t.Helper()

	ctx := context.Background()

	adminPool, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Fatalf("pgxpool.New() for database creation error = %v", err)
	}
	defer adminPool.Close()

	name := "migration_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create migration test database %s error = %v", name, err)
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

	provider, err := goose.NewProvider(
		goose.DialectPostgres,
		stdlib.OpenDBFromPool(pool),
		os.DirFS(migrationTestMigrationsDir),
		goose.WithLogger(goose.NopLogger()),
	)
	if err != nil {
		pool.Close()
		t.Fatalf("goose.NewProvider() error = %v", err)
	}

	t.Cleanup(func() {
		if err := provider.Close(); err != nil {
			t.Errorf("goose provider close error = %v", err)
		}
		pool.Close()

		// The pool is closed, but terminate any connection still attached to the isolated database so the drop below cannot fail on an open session.
		cleanupPool, err := pgxpool.New(ctx, baseURL)
		if err != nil {
			t.Errorf("reconnect to drop migration test database %s error = %v", name, err)
			return
		}
		defer cleanupPool.Close()

		if _, err := cleanupPool.Exec(
			ctx,
			"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()",
			name,
		); err != nil {
			t.Errorf("terminate connections to %s error = %v", name, err)
		}
		if _, err := cleanupPool.Exec(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
			t.Errorf("drop migration test database %s error = %v", name, err)
		}
	})

	return &migrationTestHarness{pool: pool, provider: provider}
}

// applyMigrations brings the isolated database to the version under test, leaving later migrations unapplied so each test only observes its own schema.
func applyMigrations(t *testing.T, provider *goose.Provider, wantVersion int64) {
	t.Helper()

	if _, err := provider.UpTo(context.Background(), wantVersion); err != nil {
		t.Fatalf("goose up to version %d error = %v", wantVersion, err)
	}
	assertDatabaseVersion(t, provider, wantVersion)
}

// rollbackMigrationsTo rolls the isolated database back to the version before the migration under test.
func rollbackMigrationsTo(t *testing.T, provider *goose.Provider, wantVersion int64) {
	t.Helper()

	if _, err := provider.DownTo(context.Background(), wantVersion); err != nil {
		t.Fatalf("goose down to version %d error = %v", wantVersion, err)
	}
	assertDatabaseVersion(t, provider, wantVersion)
}

func assertDatabaseVersion(t *testing.T, provider *goose.Provider, want int64) {
	t.Helper()

	version, err := provider.GetDBVersion(context.Background())
	if err != nil {
		t.Fatalf("GetDBVersion() error = %v", err)
	}
	if version != want {
		t.Errorf("database version = %d, want %d", version, want)
	}
}

// assertSplitDocumentsSchema verifies the applied schema matches specification 4.3.
func assertSplitDocumentsSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	assertDocumentColumns(t, pool, splitStatusColumns)

	checks := readTableCheckConstraints(t, pool, "documents")
	assertCheckConstraintValues(t, checks, "documents_upload_status_check", "uploading", "uploaded", "failed")
	assertCheckConstraintValues(t, checks, "documents_processing_status_check", "pending", "extracting", "summarizing", "completed", "failed")
	assertCheckConstraintValues(t, checks, "documents_deletion_status_check", "active", "deleting")
	if _, ok := checks["documents_status_check"]; ok {
		t.Error("documents_status_check still exists, want the status column and its constraint dropped")
	}

	indexes := readDocumentIndexes(t, pool)
	assertIndexColumns(t, indexes, "documents_user_id_processing_status_completed_at_idx", "user_id, processing_status, completed_at DESC")
	if _, ok := indexes["documents_user_id_status_completed_at_idx"]; ok {
		t.Error("documents_user_id_status_completed_at_idx still exists, want it replaced")
	}
}

// assertLegacyDocumentsSchema verifies the rollback restored the 00001 documents schema.
func assertLegacyDocumentsSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	assertDocumentColumns(t, pool, legacyStatusColumns)

	checks := readTableCheckConstraints(t, pool, "documents")
	assertCheckConstraintValues(t, checks, "documents_status_check", "pending", "processing", "completed", "failed", "deleting")

	indexes := readDocumentIndexes(t, pool)
	assertIndexColumns(t, indexes, "documents_user_id_status_completed_at_idx", "user_id, status, completed_at DESC")
	if _, ok := indexes["documents_user_id_processing_status_completed_at_idx"]; ok {
		t.Error("documents_user_id_processing_status_completed_at_idx still exists after rollback")
	}
}

// assertExtractionContentSchema verifies the applied schema matches specification 4.4.
func assertExtractionContentSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	assertTableColumns(t, pool, "document_contents", extractionResultColumns)

	checks := readTableCheckConstraints(t, pool, "document_contents")
	assertCheckConstraintDefinition(t, checks, "document_contents_page_count_check", "CHECK ((page_count > 0))")
	assertCheckConstraintDefinition(t, checks, "document_contents_chunk_count_check", "CHECK ((chunk_count >= 0))")
	assertCheckConstraintDefinition(t, checks, "document_contents_character_count_check", "CHECK ((character_count >= 0))")
	if len(checks) != 3 {
		t.Errorf("document_contents check constraints = %d, want 3", len(checks))
	}

	assertTableColumns(t, pool, "document_content_chunks", extractionContentChunkColumns)

	chunkChecks := readTableCheckConstraints(t, pool, "document_content_chunks")
	assertCheckConstraintDefinition(t, chunkChecks, "document_content_chunks_chunk_index_check", "CHECK ((chunk_index >= 1))")
	assertCheckConstraintDefinition(t, chunkChecks, "document_content_chunks_character_count_check", "CHECK ((character_count >= 0))")
	if len(chunkChecks) != 2 {
		t.Errorf("document_content_chunks check constraints = %d, want 2", len(chunkChecks))
	}

	assertTableKeyConstraints(t, pool, "document_contents", map[string]tableKeyConstraint{
		"document_contents_pkey":             {kind: "p", def: "PRIMARY KEY (document_id)"},
		"document_contents_document_id_fkey": {kind: "f", def: "FOREIGN KEY (document_id) REFERENCES documents(id) ON DELETE RESTRICT"},
	})
	assertTableKeyConstraints(t, pool, "document_content_chunks", map[string]tableKeyConstraint{
		"document_content_chunks_pkey":                        {kind: "p", def: "PRIMARY KEY (id)"},
		"document_content_chunks_document_id_chunk_index_key": {kind: "u", def: "UNIQUE (document_id, chunk_index)"},
		"document_content_chunks_document_id_fkey":            {kind: "f", def: "FOREIGN KEY (document_id) REFERENCES documents(id) ON DELETE RESTRICT"},
	})
}

// assertSummarizationSchema verifies the applied schema matches specification 4.7, 4.8 and 4.9.
func assertSummarizationSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	assertTableColumns(t, pool, "document_summaries", documentSummaryColumns)

	summaryChecks := readTableCheckConstraints(t, pool, "document_summaries")
	assertCheckConstraintValues(t, summaryChecks, "document_summaries_status_check", "completed", "failed")
	if len(summaryChecks) != 1 {
		t.Errorf("document_summaries check constraints = %d, want 1", len(summaryChecks))
	}

	assertTableColumns(t, pool, "summarization_runs", summarizationRunColumns)

	runChecks := readTableCheckConstraints(t, pool, "summarization_runs")
	assertCheckConstraintValues(t, runChecks, "summarization_runs_status_check", "running", "completed", "failed")
	assertCheckConstraintDefinition(t, runChecks, "summarization_runs_attempt_check", "CHECK ((attempt >= 1))")
	if len(runChecks) != 2 {
		t.Errorf("summarization_runs check constraints = %d, want 2", len(runChecks))
	}

	assertTableColumns(t, pool, "section_summaries", sectionSummaryColumns)

	sectionChecks := readTableCheckConstraints(t, pool, "section_summaries")
	assertCheckConstraintDefinition(t, sectionChecks, "section_summaries_section_index_check", "CHECK ((section_index >= 1))")
	if len(sectionChecks) != 1 {
		t.Errorf("section_summaries check constraints = %d, want 1", len(sectionChecks))
	}

	assertTableKeyConstraints(t, pool, "document_summaries", map[string]tableKeyConstraint{
		"document_summaries_pkey":             {kind: "p", def: "PRIMARY KEY (document_id)"},
		"document_summaries_document_id_fkey": {kind: "f", def: "FOREIGN KEY (document_id) REFERENCES documents(id) ON DELETE RESTRICT"},
	})
	assertTableKeyConstraints(t, pool, "summarization_runs", map[string]tableKeyConstraint{
		"summarization_runs_pkey":                   {kind: "p", def: "PRIMARY KEY (id)"},
		"summarization_runs_processing_job_id_key":  {kind: "u", def: "UNIQUE (processing_job_id)"},
		"summarization_runs_document_id_fkey":       {kind: "f", def: "FOREIGN KEY (document_id) REFERENCES documents(id) ON DELETE RESTRICT"},
		"summarization_runs_processing_job_id_fkey": {kind: "f", def: "FOREIGN KEY (processing_job_id) REFERENCES processing_jobs(id) ON DELETE RESTRICT"},
	})
	assertTableKeyConstraints(t, pool, "section_summaries", map[string]tableKeyConstraint{
		"section_summaries_pkey":                                   {kind: "p", def: "PRIMARY KEY (id)"},
		"section_summaries_summarization_run_id_fkey":              {kind: "f", def: "FOREIGN KEY (summarization_run_id) REFERENCES summarization_runs(id) ON DELETE RESTRICT"},
		"section_summaries_summarization_run_id_section_index_key": {kind: "u", def: "UNIQUE (summarization_run_id, section_index)"},
	})
}

// assertSummarizationTablesDropped verifies the rollback dropped all three summarization tables.
func assertSummarizationTablesDropped(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	for _, table := range []string{"section_summaries", "summarization_runs", "document_summaries"} {
		if tableExists(t, pool, table) {
			t.Errorf("%s still exists, want it dropped by the rollback", table)
		}
	}
}

// assertSummarizationConstraints exercises the CHECK, unique and foreign key constraints of the summarization tables.
func assertSummarizationConstraints(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()
	userID := seedMigrationTestUser(t, pool, "summarization-constraints@example.com")
	documentID := seedExtractionTestDocument(t, pool, userID, "summarization-constraints.pdf", "application/pdf", "pdf")
	otherDocumentID := seedExtractionTestDocument(t, pool, userID, "summarization-other.pdf", "application/pdf", "pdf")
	jobID := seedSummarizationTestJob(t, pool, documentID)
	otherJobID := seedSummarizationTestJob(t, pool, otherDocumentID)

	const insertSummarySQL = `INSERT INTO document_summaries (document_id, summary_jsonb, provider, model, generation_duration_ms, status)
		VALUES ($1, $2, 'openrouter', 'test-model', 100, $3)`
	const validSummaryJSON = `{"overview":"o","key_points":[],"important_findings":[],"conclusions":[],"notable_details":[]}`

	if _, err := pool.Exec(ctx, insertSummarySQL, documentID, []byte(validSummaryJSON), "running"); !isCheckViolation(err) {
		t.Errorf("insert summary with an invalid status error = %v, want a check constraint violation", err)
	}
	if _, err := pool.Exec(ctx, insertSummarySQL, documentID, []byte(validSummaryJSON), "completed"); err != nil {
		t.Fatalf("insert valid summary error = %v", err)
	}
	if _, err := pool.Exec(ctx, insertSummarySQL, documentID, []byte(validSummaryJSON), "completed"); !isUniqueViolation(err) {
		t.Errorf("insert a second summary for one document error = %v, want a unique constraint violation", err)
	}
	if _, err := pool.Exec(ctx, insertSummarySQL, uuid.NewString(), []byte(validSummaryJSON), "completed"); !isForeignKeyViolation(err) {
		t.Errorf("insert summary for an unknown document error = %v, want a foreign key violation", err)
	}
	// A document with a stored summary cannot be deleted until the summary is removed.
	if _, err := pool.Exec(ctx, `DELETE FROM documents WHERE id = $1`, documentID); !isForeignKeyViolation(err) {
		t.Errorf("delete document with a stored summary error = %v, want a foreign key violation", err)
	}

	runID := uuid.NewString()
	const insertRunSQL = `INSERT INTO summarization_runs (id, document_id, processing_job_id, attempt, status, content_fingerprint)
		VALUES ($1, $2, $3, $4, $5, 'fingerprint')`

	if _, err := pool.Exec(ctx, insertRunSQL, runID, documentID, jobID, 0, "running"); !isCheckViolation(err) {
		t.Errorf("insert run with attempt zero error = %v, want a check constraint violation", err)
	}
	if _, err := pool.Exec(ctx, insertRunSQL, runID, documentID, jobID, 1, "queued"); !isCheckViolation(err) {
		t.Errorf("insert run with an invalid status error = %v, want a check constraint violation", err)
	}
	if _, err := pool.Exec(ctx, insertRunSQL, runID, documentID, jobID, 1, "running"); err != nil {
		t.Fatalf("insert valid run error = %v", err)
	}
	if _, err := pool.Exec(ctx, insertRunSQL, uuid.NewString(), otherDocumentID, jobID, 1, "running"); !isUniqueViolation(err) {
		t.Errorf("insert a second run for one job error = %v, want a unique constraint violation", err)
	}
	if _, err := pool.Exec(ctx, insertRunSQL, uuid.NewString(), documentID, uuid.NewString(), 1, "running"); !isForeignKeyViolation(err) {
		t.Errorf("insert run for an unknown job error = %v, want a foreign key violation", err)
	}
	if _, err := pool.Exec(ctx, insertRunSQL, uuid.NewString(), uuid.NewString(), otherJobID, 1, "running"); !isForeignKeyViolation(err) {
		t.Errorf("insert run for an unknown document error = %v, want a foreign key violation", err)
	}

	const insertSectionSQL = `INSERT INTO section_summaries (summarization_run_id, section_index, source_chunk_indices, summary_text)
		VALUES ($1, $2, ARRAY[1, 2], 'section summary')`

	if _, err := pool.Exec(ctx, insertSectionSQL, runID, 0); !isCheckViolation(err) {
		t.Errorf("insert section with index zero error = %v, want a check constraint violation", err)
	}
	if _, err := pool.Exec(ctx, insertSectionSQL, runID, 1); err != nil {
		t.Fatalf("insert valid section error = %v", err)
	}
	if _, err := pool.Exec(ctx, insertSectionSQL, runID, 1); !isUniqueViolation(err) {
		t.Errorf("insert a duplicate section index error = %v, want a unique constraint violation", err)
	}
	if _, err := pool.Exec(ctx, insertSectionSQL, uuid.NewString(), 1); !isForeignKeyViolation(err) {
		t.Errorf("insert section for an unknown run error = %v, want a foreign key violation", err)
	}
	// A run with stored sections cannot be deleted until the sections are removed.
	if _, err := pool.Exec(ctx, `DELETE FROM summarization_runs WHERE id = $1`, runID); !isForeignKeyViolation(err) {
		t.Errorf("delete run with stored sections error = %v, want a foreign key violation", err)
	}
}

// seedSummarizationTestJob inserts a processing job row for a document and returns its id.
func seedSummarizationTestJob(t *testing.T, pool *pgxpool.Pool, documentID string) string {
	t.Helper()

	id := uuid.NewString()
	if _, err := pool.Exec(
		context.Background(),
		"INSERT INTO processing_jobs (id, document_id) VALUES ($1, $2)",
		id, documentID,
	); err != nil {
		t.Fatalf("insert processing job error = %v", err)
	}

	return id
}

// assertLegacyContentSchema verifies the rollback restored the 00001 document_contents shape and dropped the chunk table.
func assertLegacyContentSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	assertTableColumns(t, pool, "document_contents", legacyContentColumns)

	if checks := readTableCheckConstraints(t, pool, "document_contents"); len(checks) != 0 {
		t.Errorf("document_contents check constraints after rollback = %d, want 0", len(checks))
	}

	assertTableKeyConstraints(t, pool, "document_contents", map[string]tableKeyConstraint{
		"document_contents_pkey":             {kind: "p", def: "PRIMARY KEY (document_id)"},
		"document_contents_document_id_fkey": {kind: "f", def: "FOREIGN KEY (document_id) REFERENCES documents(id) ON DELETE RESTRICT"},
	})

	if tableExists(t, pool, "document_content_chunks") {
		t.Error("document_content_chunks still exists, want it dropped by the rollback")
	}
}

// assertLegacyContentAcceptsWrites inserts a legacy content row to confirm the rolled back columns are writable again.
func assertLegacyContentAcceptsWrites(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	userID := seedMigrationTestUser(t, pool, "legacy-content@example.com")
	documentID := seedExtractionTestDocument(t, pool, userID, "legacy-content.pdf", "application/pdf", "pdf")

	const insertSQL = `INSERT INTO document_contents (document_id, extracted_text, summary, source_references)
		VALUES ($1, $2, $3, $4)`
	if _, err := pool.Exec(
		context.Background(),
		insertSQL,
		documentID,
		"extracted text",
		"summary text",
		[]byte(`{"version":1}`),
	); err != nil {
		t.Fatalf("insert legacy content row error = %v", err)
	}
}

// assertOrderedChunks inserts a three-chunk result out of order, a text-free page, a chunk from a format without pages and a zero-chunk result, then reads them back ordered by chunk_index.
func assertOrderedChunks(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()
	userID := seedMigrationTestUser(t, pool, "ordered-chunks@example.com")
	documentID := seedExtractionTestDocument(t, pool, userID, "ordered-chunks.pdf", "application/pdf", "pdf")

	const insertResultSQL = `INSERT INTO document_contents (document_id, extractor, page_count, chunk_count, character_count)
		VALUES ($1, $2, $3, $4, $5)`
	if _, err := pool.Exec(ctx, insertResultSQL, documentID, "pdf", 3, 3, 18); err != nil {
		t.Fatalf("insert extraction result error = %v", err)
	}

	const insertChunkSQL = `INSERT INTO document_content_chunks (document_id, chunk_index, page_number, text, character_count)
		VALUES ($1, $2, $3, $4, $5)`
	chunkRows := []struct {
		index      int
		page       int
		text       string
		characters int
	}{
		{index: 2, page: 2, text: "", characters: 0},
		{index: 3, page: 3, text: "page three", characters: 10},
		{index: 1, page: 1, text: "page one", characters: 8},
	}
	for _, chunk := range chunkRows {
		if _, err := pool.Exec(ctx, insertChunkSQL, documentID, chunk.index, chunk.page, chunk.text, chunk.characters); err != nil {
			t.Fatalf("insert chunk %d error = %v", chunk.index, err)
		}
	}

	type readChunk struct {
		index      int
		page       int
		text       string
		characters int
	}
	want := []readChunk{
		{index: 1, page: 1, text: "page one", characters: 8},
		{index: 2, page: 2, text: "", characters: 0},
		{index: 3, page: 3, text: "page three", characters: 10},
	}

	rows, err := pool.Query(
		ctx,
		`SELECT chunk_index, page_number, text, character_count
		   FROM document_content_chunks
		  WHERE document_id = $1
		  ORDER BY chunk_index`,
		documentID,
	)
	if err != nil {
		t.Fatalf("read ordered chunks error = %v", err)
	}
	defer rows.Close()

	var got []readChunk
	for rows.Next() {
		var chunk readChunk
		if err := rows.Scan(&chunk.index, &chunk.page, &chunk.text, &chunk.characters); err != nil {
			t.Fatalf("scan ordered chunk error = %v", err)
		}
		got = append(got, chunk)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ordered chunks error = %v", err)
	}

	if len(got) != len(want) {
		t.Fatalf("ordered chunks = %d, want %d", len(got), len(want))
	}
	for i, wantChunk := range want {
		if got[i] != wantChunk {
			t.Errorf("chunk at position %d = %+v, want %+v", i, got[i], wantChunk)
		}
	}

	assertPageLessChunk(t, pool, userID)
	assertZeroChunkResult(t, pool, userID)
}

// assertPageLessChunk stores a single chunk from a format without pages and reads it back with a NULL page number.
func assertPageLessChunk(t *testing.T, pool *pgxpool.Pool, userID string) {
	t.Helper()

	ctx := context.Background()
	documentID := seedExtractionTestDocument(t, pool, userID, "page-less.txt", "text/plain", "txt")

	if _, err := pool.Exec(
		ctx,
		`INSERT INTO document_contents (document_id, extractor, page_count, chunk_count, character_count)
		 VALUES ($1, 'txt', 1, 1, 10)`,
		documentID,
	); err != nil {
		t.Fatalf("insert page-less extraction result error = %v", err)
	}
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO document_content_chunks (document_id, chunk_index, page_number, text, character_count)
		 VALUES ($1, 1, NULL, 'plain text', 10)`,
		documentID,
	); err != nil {
		t.Fatalf("insert page-less chunk error = %v", err)
	}

	var index int
	var pageNumber *int
	var text string
	if err := pool.QueryRow(
		ctx,
		`SELECT chunk_index, page_number, text FROM document_content_chunks WHERE document_id = $1`,
		documentID,
	).Scan(&index, &pageNumber, &text); err != nil {
		t.Fatalf("read page-less chunk error = %v", err)
	}
	if index != 1 {
		t.Errorf("page-less chunk chunk_index = %d, want 1", index)
	}
	if pageNumber != nil {
		t.Errorf("page-less chunk page_number = %d, want NULL", *pageNumber)
	}
	if text != "plain text" {
		t.Errorf("page-less chunk text = %q, want %q", text, "plain text")
	}
}

// assertZeroChunkResult stores an extraction result with no chunks and confirms no chunk rows exist for it.
func assertZeroChunkResult(t *testing.T, pool *pgxpool.Pool, userID string) {
	t.Helper()

	ctx := context.Background()
	documentID := seedExtractionTestDocument(t, pool, userID, "zero-chunks.pdf", "application/pdf", "pdf")

	if _, err := pool.Exec(
		ctx,
		`INSERT INTO document_contents (document_id, extractor, page_count, chunk_count, character_count)
		 VALUES ($1, 'pdf', 1, 0, 0)`,
		documentID,
	); err != nil {
		t.Fatalf("insert zero-chunk extraction result error = %v", err)
	}

	var chunks int
	if err := pool.QueryRow(
		ctx,
		`SELECT count(*) FROM document_content_chunks WHERE document_id = $1`,
		documentID,
	).Scan(&chunks); err != nil {
		t.Fatalf("count zero-chunk rows error = %v", err)
	}
	if chunks != 0 {
		t.Errorf("chunk rows for a zero-chunk result = %d, want 0", chunks)
	}
}

// assertExtractionContentConstraints exercises the CHECK, unique and foreign key constraints of the reshaped tables.
func assertExtractionContentConstraints(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()
	userID := seedMigrationTestUser(t, pool, "extraction-constraints@example.com")
	documentID := seedExtractionTestDocument(t, pool, userID, "extraction-constraints.pdf", "application/pdf", "pdf")

	invalidResults := []struct {
		name           string
		pageCount      int
		chunkCount     int
		characterCount int
	}{
		{name: "page count", pageCount: 0, chunkCount: 1, characterCount: 4},
		{name: "chunk count", pageCount: 1, chunkCount: -1, characterCount: 4},
		{name: "character count", pageCount: 1, chunkCount: 1, characterCount: -1},
	}
	for _, row := range invalidResults {
		_, err := pool.Exec(
			ctx,
			`INSERT INTO document_contents (document_id, extractor, page_count, chunk_count, character_count)
			 VALUES ($1, 'pdf', $2, $3, $4)`,
			documentID,
			row.pageCount,
			row.chunkCount,
			row.characterCount,
		)
		if !isCheckViolation(err) {
			t.Errorf("insert result with invalid %s error = %v, want a check constraint violation", row.name, err)
		}
	}

	// The smallest valid result is accepted: one page, no chunks and zero characters.
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO document_contents (document_id, extractor, page_count, chunk_count, character_count)
		 VALUES ($1, 'pdf', 1, 0, 0)`,
		documentID,
	); err != nil {
		t.Errorf("insert result with the smallest valid counts error = %v, want it accepted", err)
	}

	const insertChunkSQL = `INSERT INTO document_content_chunks (document_id, chunk_index, page_number, text, character_count)
		VALUES ($1, $2, $3, $4, $5)`

	invalidChunks := []struct {
		name           string
		index          int
		characterCount int
	}{
		{name: "chunk index", index: 0, characterCount: 4},
		{name: "character count", index: 1, characterCount: -1},
	}
	for _, row := range invalidChunks {
		_, err := pool.Exec(ctx, insertChunkSQL, documentID, row.index, 1, "page text", row.characterCount)
		if !isCheckViolation(err) {
			t.Errorf("insert chunk with invalid %s error = %v, want a check constraint violation", row.name, err)
		}
	}

	if _, err := pool.Exec(ctx, insertChunkSQL, documentID, 1, 1, "page text", 9); err != nil {
		t.Fatalf("insert first chunk error = %v", err)
	}
	if _, err := pool.Exec(ctx, insertChunkSQL, documentID, 1, 2, "duplicate index", 15); !isUniqueViolation(err) {
		t.Errorf("insert duplicate chunk index error = %v, want a unique constraint violation", err)
	}

	orphanDocumentID := uuid.NewString()
	if _, err := pool.Exec(ctx, insertChunkSQL, orphanDocumentID, 1, nil, "orphan", 6); !isForeignKeyViolation(err) {
		t.Errorf("insert chunk for an unknown document error = %v, want a foreign key violation", err)
	}

	// A document with stored content cannot be deleted until the content is removed.
	if _, err := pool.Exec(ctx, `DELETE FROM documents WHERE id = $1`, documentID); !isForeignKeyViolation(err) {
		t.Errorf("delete document with stored content error = %v, want a foreign key violation", err)
	}
}

// assertDocumentColumns compares columns by name because the ALTER TABLE split appends the lifecycle columns, so their ordinal position differs from the column order used in the specification tables.
func assertDocumentColumns(t *testing.T, pool *pgxpool.Pool, want []documentColumn) {
	t.Helper()

	assertTableColumns(t, pool, "documents", want)
}

// assertTableColumns compares columns by name because the ALTER TABLE operations append columns, so their ordinal position differs from the column order used in the specification tables.
func assertTableColumns(t *testing.T, pool *pgxpool.Pool, table string, want []documentColumn) {
	t.Helper()

	ctx := context.Background()
	rows, err := pool.Query(
		ctx,
		`SELECT column_name, data_type, coalesce(character_maximum_length::text, ''), is_nullable, coalesce(column_default, '')
		   FROM information_schema.columns
		  WHERE table_schema = current_schema() AND table_name = $1
		  ORDER BY column_name`,
		table,
	)
	if err != nil {
		t.Fatalf("read %s columns error = %v", table, err)
	}
	defer rows.Close()

	got := make(map[string]documentColumn)
	for rows.Next() {
		var column documentColumn
		if err := rows.Scan(&column.name, &column.dataType, &column.length, &column.nullable, &column.def); err != nil {
			t.Fatalf("scan %s column error = %v", table, err)
		}
		column.def = normalizeColumnDefault(column.def)
		got[column.name] = column
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s columns error = %v", table, err)
	}

	if len(got) != len(want) {
		t.Fatalf("%s columns = %d (%s), want %d", table, len(got), columnNames(got), len(want))
	}
	for _, wantColumn := range want {
		gotColumn, ok := got[wantColumn.name]
		if !ok {
			t.Errorf("%s column %s is missing, want it with type %s", table, wantColumn.name, wantColumn.dataType)
			continue
		}
		if gotColumn != wantColumn {
			t.Errorf("%s column %s = %+v, want %+v", table, wantColumn.name, gotColumn, wantColumn)
		}
	}
}

// readTableCheckConstraints returns the CHECK constraints of a table by name.
func readTableCheckConstraints(t *testing.T, pool *pgxpool.Pool, table string) map[string]string {
	t.Helper()

	ctx := context.Background()
	rows, err := pool.Query(
		ctx,
		`SELECT conname, pg_get_constraintdef(oid)
		   FROM pg_constraint
		  WHERE conrelid = to_regclass($1) AND contype = 'c'
		  ORDER BY conname`,
		table,
	)
	if err != nil {
		t.Fatalf("read %s check constraints error = %v", table, err)
	}
	defer rows.Close()

	constraints := make(map[string]string)
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			t.Fatalf("scan %s check constraint error = %v", table, err)
		}
		constraints[name] = definition
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s check constraints error = %v", table, err)
	}
	return constraints
}

// readTableKeyConstraints returns the primary key, unique and foreign key constraints of a table by name.
func readTableKeyConstraints(t *testing.T, pool *pgxpool.Pool, table string) map[string]tableKeyConstraint {
	t.Helper()

	ctx := context.Background()
	rows, err := pool.Query(
		ctx,
		`SELECT conname, contype, pg_get_constraintdef(oid)
		   FROM pg_constraint
		  WHERE conrelid = to_regclass($1) AND contype IN ('p', 'u', 'f')
		  ORDER BY conname`,
		table,
	)
	if err != nil {
		t.Fatalf("read %s key constraints error = %v", table, err)
	}
	defer rows.Close()

	constraints := make(map[string]tableKeyConstraint)
	for rows.Next() {
		var constraint tableKeyConstraint
		var name string
		if err := rows.Scan(&name, &constraint.kind, &constraint.def); err != nil {
			t.Fatalf("scan %s key constraint error = %v", table, err)
		}
		constraints[name] = constraint
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s key constraints error = %v", table, err)
	}
	return constraints
}

// assertTableKeyConstraints verifies the table carries exactly the expected key constraints.
func assertTableKeyConstraints(t *testing.T, pool *pgxpool.Pool, table string, want map[string]tableKeyConstraint) {
	t.Helper()

	got := readTableKeyConstraints(t, pool, table)
	if len(got) != len(want) {
		t.Fatalf("%s key constraints = %d, want %d", table, len(got), len(want))
	}
	for name, wantConstraint := range want {
		gotConstraint, ok := got[name]
		if !ok {
			t.Errorf("%s key constraint %s is missing, want a %s constraint", table, name, wantConstraint.kind)
			continue
		}
		if gotConstraint != wantConstraint {
			t.Errorf("%s key constraint %s = %q (%s), want %q (%s)",
				table, name, gotConstraint.def, gotConstraint.kind, wantConstraint.def, wantConstraint.kind)
		}
	}
}

// assertCheckConstraintDefinition verifies a named CHECK constraint reports the expected definition.
func assertCheckConstraintDefinition(t *testing.T, checks map[string]string, name, want string) {
	t.Helper()

	definition, ok := checks[name]
	if !ok {
		t.Errorf("check constraint %s is missing, want it with definition %q", name, want)
		return
	}
	if definition != want {
		t.Errorf("check constraint %s = %q, want %q", name, definition, want)
	}
}

func readDocumentIndexes(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()

	ctx := context.Background()
	rows, err := pool.Query(
		ctx,
		`SELECT indexname, indexdef FROM pg_indexes WHERE tablename = 'documents' ORDER BY indexname`,
	)
	if err != nil {
		t.Fatalf("read documents indexes error = %v", err)
	}
	defer rows.Close()

	indexes := make(map[string]string)
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			t.Fatalf("scan documents index error = %v", err)
		}
		indexes[name] = definition
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate documents indexes error = %v", err)
	}
	return indexes
}

func assertCheckConstraintValues(t *testing.T, checks map[string]string, name string, want ...string) {
	t.Helper()

	definition, ok := checks[name]
	if !ok {
		t.Errorf("check constraint %s is missing, want it on documents", name)
		return
	}
	got := allowedCheckValues(definition)
	if !equalStrings(got, want) {
		t.Errorf("check constraint %s allows %v, want %v", name, got, want)
	}
}

func assertIndexColumns(t *testing.T, indexes map[string]string, name, wantColumns string) {
	t.Helper()

	definition, ok := indexes[name]
	if !ok {
		t.Errorf("index %s is missing, want it on documents", name)
		return
	}
	if !strings.Contains(definition, "("+wantColumns+")") {
		t.Errorf("index %s = %q, want it on (%s)", name, definition, wantColumns)
	}
}

func seedMigrationTestUser(t *testing.T, pool *pgxpool.Pool, email string) string {
	t.Helper()

	id := uuid.NewString()
	if _, err := pool.Exec(
		context.Background(),
		"INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)",
		id, email, "argon2id-placeholder-hash",
	); err != nil {
		t.Fatalf("insert user error = %v", err)
	}
	return id
}

// seedExtractionTestDocument inserts a document row in the 00003 lifecycle shape with the given upload format and returns its id.
func seedExtractionTestDocument(t *testing.T, pool *pgxpool.Pool, userID, filename, mimeType, extension string) string {
	t.Helper()

	id := uuid.NewString()
	const insertSQL = `INSERT INTO documents (id, user_id, original_filename, storage_key, mime_type, file_extension, file_size_bytes, sha256)
		VALUES ($1, $2, $3, $4, $5, $6, 2048, $7)`
	if _, err := pool.Exec(
		context.Background(),
		insertSQL,
		id, userID, filename, "extraction/"+filename, mimeType, extension, placeholderFileHash(),
	); err != nil {
		t.Fatalf("insert extraction test document error = %v", err)
	}
	return id
}

// truncateMigrationTestTables empties every application table so the next migration step starts from an empty schema. Tables created by later migrations join the statement only when the migration under test has created them.
func truncateMigrationTestTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	ctx := context.Background()

	tables := "document_contents, processing_jobs, document_cleanup_jobs, documents, sessions, users"
	if tableExists(t, pool, "document_content_chunks") {
		tables = "document_content_chunks, " + tables
	}
	if tableExists(t, pool, "section_summaries") {
		tables = "section_summaries, summarization_runs, document_summaries, " + tables
	}

	if _, err := pool.Exec(ctx, "TRUNCATE "+tables); err != nil {
		t.Fatalf("truncate migration test tables error = %v", err)
	}
}

func tableExists(t *testing.T, pool *pgxpool.Pool, table string) bool {
	t.Helper()

	var exists bool
	if err := pool.QueryRow(
		context.Background(),
		"SELECT to_regclass($1) IS NOT NULL",
		table,
	).Scan(&exists); err != nil {
		t.Fatalf("check table %s exists error = %v", table, err)
	}
	return exists
}

// placeholderFileHash returns a deterministic 64-character stand-in for a document checksum.
func placeholderFileHash() string {
	return strings.Repeat("0", 64)
}

func seedLegacyDocuments(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	userID := seedMigrationTestUser(t, pool, "legacy-status@example.com")
	for _, status := range []string{"pending", "processing", "completed", "failed", "deleting"} {
		const insertSQL = `INSERT INTO documents (user_id, original_filename, storage_key, mime_type, file_extension, file_size_bytes, sha256, status)
			VALUES ($1, $2, $3, 'application/pdf', 'pdf', 2048, $4, $5)`
		if _, err := pool.Exec(
			context.Background(),
			insertSQL,
			userID,
			"legacy-"+status+".pdf",
			"legacy/"+status+".pdf",
			placeholderFileHash(),
			status,
		); err != nil {
			t.Fatalf("insert legacy document with status %q error = %v", status, err)
		}
	}
}

// seedDefaultLifecycleDocument inserts a document row without lifecycle values so the column defaults of the applied migration are exercised.
func seedDefaultLifecycleDocument(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	userID := seedMigrationTestUser(t, pool, "default-lifecycle@example.com")
	const insertSQL = `INSERT INTO documents (user_id, original_filename, storage_key, mime_type, file_extension, file_size_bytes, sha256)
		VALUES ($1, $2, $3, 'application/pdf', 'pdf', 2048, $4)`
	if _, err := pool.Exec(
		context.Background(),
		insertSQL,
		userID,
		"default-lifecycle.pdf",
		"default/lifecycle.pdf",
		placeholderFileHash(),
	); err != nil {
		t.Fatalf("insert document with default lifecycle values error = %v", err)
	}
}

func seedLifecycleOnlyDocuments(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	userID := seedMigrationTestUser(t, pool, "lifecycle-only@example.com")
	rows := []struct {
		filename   string
		upload     string
		processing string
		deletion   string
	}{
		{filename: "new-uploading.pdf", upload: "uploading", processing: "pending", deletion: "active"},
		{filename: "new-summarizing.pdf", upload: "uploaded", processing: "summarizing", deletion: "active"},
		{filename: "new-upload-failed.pdf", upload: "failed", processing: "pending", deletion: "active"},
		{filename: "new-completed-deleting.pdf", upload: "uploaded", processing: "completed", deletion: "deleting"},
	}
	for _, row := range rows {
		const insertSQL = `INSERT INTO documents (user_id, original_filename, storage_key, mime_type, file_extension, file_size_bytes, sha256, upload_status, processing_status, deletion_status)
			VALUES ($1, $2, $3, 'application/pdf', 'pdf', 2048, $4, $5, $6, $7)`
		if _, err := pool.Exec(
			context.Background(),
			insertSQL,
			userID,
			row.filename,
			"new/"+row.filename,
			placeholderFileHash(),
			row.upload,
			row.processing,
			row.deletion,
		); err != nil {
			t.Fatalf("insert document %s error = %v", row.filename, err)
		}
	}
}

func assertBackfilledLifecycle(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	want := map[string][3]string{
		"legacy-pending.pdf":    {"uploaded", "pending", "active"},
		"legacy-processing.pdf": {"uploaded", "extracting", "active"},
		"legacy-completed.pdf":  {"uploaded", "completed", "active"},
		"legacy-failed.pdf":     {"uploaded", "failed", "active"},
		"legacy-deleting.pdf":   {"uploaded", "pending", "deleting"},
	}

	ctx := context.Background()
	rows, err := pool.Query(
		ctx,
		"SELECT original_filename, upload_status, processing_status, deletion_status FROM documents",
	)
	if err != nil {
		t.Fatalf("read backfilled documents error = %v", err)
	}
	defer rows.Close()

	var read int
	for rows.Next() {
		var filename, upload, processing, deletion string
		if err := rows.Scan(&filename, &upload, &processing, &deletion); err != nil {
			t.Fatalf("scan backfilled document error = %v", err)
		}
		expected, ok := want[filename]
		if !ok {
			t.Errorf("unexpected document row %q after backfill", filename)
			continue
		}
		if got := [3]string{upload, processing, deletion}; got != expected {
			t.Errorf("document %q lifecycle = (%s, %s, %s), want (%s, %s, %s)",
				filename, upload, processing, deletion, expected[0], expected[1], expected[2])
		}
		delete(want, filename)
		read++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate backfilled documents error = %v", err)
	}
	if read != 5 {
		t.Errorf("backfilled document rows = %d, want 5", read)
	}
	if len(want) != 0 {
		t.Errorf("documents missing after backfill: %v", want)
	}
}

func assertDefaultLifecycleValues(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	var upload, processing, deletion string
	err := pool.QueryRow(
		context.Background(),
		"SELECT upload_status, processing_status, deletion_status FROM documents WHERE original_filename = 'default-lifecycle.pdf'",
	).Scan(&upload, &processing, &deletion)
	if err != nil {
		t.Fatalf("read default lifecycle values error = %v", err)
	}
	if upload != "uploading" || processing != "pending" || deletion != "active" {
		t.Errorf("default lifecycle = (%s, %s, %s), want (uploading, pending, active)", upload, processing, deletion)
	}
}

func assertLifecycleCheckConstraints(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	userID := seedMigrationTestUser(t, pool, "check-constraint@example.com")
	ctx := context.Background()

	const insertSQL = `INSERT INTO documents (user_id, original_filename, storage_key, mime_type, file_extension, file_size_bytes, sha256, upload_status, processing_status, deletion_status)
		VALUES ($1, $2, $3, 'application/pdf', 'pdf', 2048, $4, $5, $6, $7)`

	invalid := []struct {
		name       string
		upload     string
		processing string
		deletion   string
	}{
		{name: "upload status", upload: "stored", processing: "pending", deletion: "active"},
		{name: "processing status", upload: "uploading", processing: "extracted", deletion: "active"},
		{name: "deletion status", upload: "uploading", processing: "pending", deletion: "deleted"},
	}
	for _, row := range invalid {
		_, err := pool.Exec(ctx, insertSQL, userID, "invalid-"+row.name+".pdf", "invalid/"+row.name+".pdf", placeholderFileHash(), row.upload, row.processing, row.deletion)
		if !isCheckViolation(err) {
			t.Errorf("insert with invalid %s error = %v, want a check constraint violation", row.name, err)
		}
	}

	// Every allowed value must be accepted, including the states the legacy schema could not express.
	for _, upload := range []string{"uploading", "uploaded", "failed"} {
		filename := "valid-upload-" + upload + ".pdf"
		if _, err := pool.Exec(ctx, insertSQL, userID, filename, "valid/"+filename, placeholderFileHash(), upload, "pending", "active"); err != nil {
			t.Errorf("insert with upload_status %q error = %v, want it accepted", upload, err)
		}
	}
	for _, processing := range []string{"pending", "extracting", "summarizing", "completed", "failed"} {
		filename := "valid-processing-" + processing + ".pdf"
		if _, err := pool.Exec(ctx, insertSQL, userID, filename, "valid/"+filename, placeholderFileHash(), "uploaded", processing, "active"); err != nil {
			t.Errorf("insert with processing_status %q error = %v, want it accepted", processing, err)
		}
	}
	for _, deletion := range []string{"active", "deleting"} {
		filename := "valid-deletion-" + deletion + ".pdf"
		if _, err := pool.Exec(ctx, insertSQL, userID, filename, "valid/"+filename, placeholderFileHash(), "uploaded", "pending", deletion); err != nil {
			t.Errorf("insert with deletion_status %q error = %v, want it accepted", deletion, err)
		}
	}
}

func assertReconstructedStatus(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	want := map[string]string{
		"legacy-pending.pdf":               "pending",
		"legacy-processing.pdf":            "processing",
		"legacy-completed.pdf":             "completed",
		"legacy-failed.pdf":                "failed",
		"legacy-deleting.pdf":              "deleting",
		"default-lifecycle.pdf":            "pending",
		"new-uploading.pdf":                "pending",
		"new-summarizing.pdf":              "processing",
		"new-upload-failed.pdf":            "failed",
		"new-completed-deleting.pdf":       "deleting",
		"valid-upload-uploading.pdf":       "pending",
		"valid-upload-uploaded.pdf":        "pending",
		"valid-upload-failed.pdf":          "failed",
		"valid-processing-pending.pdf":     "pending",
		"valid-processing-extracting.pdf":  "processing",
		"valid-processing-summarizing.pdf": "processing",
		"valid-processing-completed.pdf":   "completed",
		"valid-processing-failed.pdf":      "failed",
		"valid-deletion-active.pdf":        "pending",
		"valid-deletion-deleting.pdf":      "deleting",
	}

	ctx := context.Background()
	rows, err := pool.Query(ctx, "SELECT original_filename, status FROM documents")
	if err != nil {
		t.Fatalf("read reconstructed documents error = %v", err)
	}
	defer rows.Close()

	expectedRows := len(want)
	var read int
	for rows.Next() {
		var filename, status string
		if err := rows.Scan(&filename, &status); err != nil {
			t.Fatalf("scan reconstructed document error = %v", err)
		}
		expected, ok := want[filename]
		if !ok {
			t.Errorf("unexpected document row %q after rollback", filename)
			continue
		}
		if status != expected {
			t.Errorf("document %q reconstructed status = %q, want %q", filename, status, expected)
		}
		delete(want, filename)
		read++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate reconstructed documents error = %v", err)
	}
	if read != expectedRows {
		t.Errorf("reconstructed document rows = %d, want %d", read, expectedRows)
	}
	if len(want) != 0 {
		t.Errorf("documents missing after rollback: %v", want)
	}
}

func isCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514"
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// isForeignKeyViolation reports a foreign key violation. ON DELETE RESTRICT reports 23001 while a rejected write reports 23503.
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "23503" || pgErr.Code == "23001")
}

func normalizeColumnDefault(def string) string {
	return strings.TrimSpace(strings.ReplaceAll(def, "::character varying", ""))
}

func columnNames(columns map[string]documentColumn) string {
	names := make([]string, 0, len(columns))
	for name := range columns {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

var checkConstraintValuePattern = regexp.MustCompile(`'([^']*)'`)

func allowedCheckValues(definition string) []string {
	matches := checkConstraintValuePattern.FindAllStringSubmatch(definition, -1)
	values := make([]string, 0, len(matches))
	for _, match := range matches {
		values = append(values, match[1])
	}
	sort.Strings(values)
	return values
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	for i := range got {
		if got[i] != sortedWant[i] {
			return false
		}
	}
	return true
}
