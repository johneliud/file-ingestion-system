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

// Migration versions surrounding the documents.status split:
//   - preStatusSplitVersion is the schema produced by 00001 and 00002, where documents
//     still carries the single legacy status column.
//   - statusSplitVersion is the version applied by the migration under test.
const (
	preStatusSplitVersion int64 = 2
	statusSplitVersion    int64 = 3
)

// documentColumn is the expected information_schema metadata of a documents column.
type documentColumn struct {
	name     string
	dataType string
	length   string
	nullable string
	def      string
}

// splitStatusColumns is the documents column set defined by database design
// specification 4.3, with status replaced by the three lifecycle columns.
var splitStatusColumns = []documentColumn{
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
var legacyStatusColumns = []documentColumn{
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

// TestDocumentsStatusLifecycleMigration applies and rolls back migration 00003 against an
// isolated PostgreSQL database and verifies the schema, the backfill, and the reconstruction
// defined in database design specification sections 4.3 and 7.1.
func TestDocumentsStatusLifecycleMigration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	harness := newMigrationTestHarness(t, url)

	t.Run("applies the split to a clean database", func(t *testing.T) {
		applyMigrations(t, harness.provider)
		assertSplitDocumentsSchema(t, harness.pool)
	})

	t.Run("rolls back to the legacy status column", func(t *testing.T) {
		rollbackLatestMigration(t, harness.provider)
		assertLegacyDocumentsSchema(t, harness.pool)
	})

	t.Run("backfills the lifecycle columns from the legacy status", func(t *testing.T) {
		seedLegacyDocuments(t, harness.pool)
		applyMigrations(t, harness.provider)
		assertSplitDocumentsSchema(t, harness.pool)
		assertBackfilledLifecycle(t, harness.pool)
		seedDefaultLifecycleDocument(t, harness.pool)
		assertDefaultLifecycleValues(t, harness.pool)
		assertLifecycleCheckConstraints(t, harness.pool)
	})

	t.Run("reconstructs the legacy status on rollback", func(t *testing.T) {
		seedLifecycleOnlyDocuments(t, harness.pool)
		rollbackLatestMigration(t, harness.provider)
		assertLegacyDocumentsSchema(t, harness.pool)
		assertReconstructedStatus(t, harness.pool)
	})
}

// migrationTestHarness bundles the isolated database and its migration provider.
type migrationTestHarness struct {
	pool     *pgxpool.Pool
	provider *goose.Provider
}

// newMigrationTestHarness creates a dedicated database on the test server so the migration
// state under test cannot collide with the other integration tests, and drops it afterwards.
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
		provider.Close()
		pool.Close()

		// The pool is closed, but terminate any connection still attached to the
		// isolated database so the drop below cannot fail on an open session.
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

func applyMigrations(t *testing.T, provider *goose.Provider) {
	t.Helper()

	if _, err := provider.Up(context.Background()); err != nil {
		t.Fatalf("goose up error = %v", err)
	}
	assertDatabaseVersion(t, provider, statusSplitVersion)
}

func rollbackLatestMigration(t *testing.T, provider *goose.Provider) {
	t.Helper()

	if _, err := provider.Down(context.Background()); err != nil {
		t.Fatalf("goose down error = %v", err)
	}
	assertDatabaseVersion(t, provider, preStatusSplitVersion)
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

	checks := readDocumentCheckConstraints(t, pool)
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

	checks := readDocumentCheckConstraints(t, pool)
	assertCheckConstraintValues(t, checks, "documents_status_check", "pending", "processing", "completed", "failed", "deleting")

	indexes := readDocumentIndexes(t, pool)
	assertIndexColumns(t, indexes, "documents_user_id_status_completed_at_idx", "user_id, status, completed_at DESC")
	if _, ok := indexes["documents_user_id_processing_status_completed_at_idx"]; ok {
		t.Error("documents_user_id_processing_status_completed_at_idx still exists after rollback")
	}
}

// assertDocumentColumns verifies the documents column set by name. The migration adds the
// lifecycle columns with ALTER TABLE, so PostgreSQL appends them after the original columns
// and the ordinal position differs from the column order used in the specification tables.
func assertDocumentColumns(t *testing.T, pool *pgxpool.Pool, want []documentColumn) {
	t.Helper()

	ctx := context.Background()
	rows, err := pool.Query(
		ctx,
		`SELECT column_name, data_type, coalesce(character_maximum_length::text, ''), is_nullable, coalesce(column_default, '')
		   FROM information_schema.columns
		  WHERE table_schema = current_schema() AND table_name = 'documents'
		  ORDER BY column_name`,
	)
	if err != nil {
		t.Fatalf("read documents columns error = %v", err)
	}
	defer rows.Close()

	got := make(map[string]documentColumn)
	for rows.Next() {
		var column documentColumn
		if err := rows.Scan(&column.name, &column.dataType, &column.length, &column.nullable, &column.def); err != nil {
			t.Fatalf("scan documents column error = %v", err)
		}
		column.def = normalizeColumnDefault(column.def)
		got[column.name] = column
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate documents columns error = %v", err)
	}

	if len(got) != len(want) {
		t.Fatalf("documents columns = %d (%s), want %d", len(got), columnNames(got), len(want))
	}
	for _, wantColumn := range want {
		gotColumn, ok := got[wantColumn.name]
		if !ok {
			t.Errorf("documents column %s is missing, want it with type %s", wantColumn.name, wantColumn.dataType)
			continue
		}
		if gotColumn != wantColumn {
			t.Errorf("documents column %s = %+v, want %+v", wantColumn.name, gotColumn, wantColumn)
		}
	}
}

func readDocumentCheckConstraints(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()

	ctx := context.Background()
	rows, err := pool.Query(
		ctx,
		`SELECT conname, pg_get_constraintdef(oid)
		   FROM pg_constraint
		  WHERE conrelid = to_regclass('documents') AND contype = 'c'
		  ORDER BY conname`,
	)
	if err != nil {
		t.Fatalf("read documents check constraints error = %v", err)
	}
	defer rows.Close()

	constraints := make(map[string]string)
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			t.Fatalf("scan documents check constraint error = %v", err)
		}
		constraints[name] = definition
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate documents check constraints error = %v", err)
	}
	return constraints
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

// seedDefaultLifecycleDocument inserts a document row without lifecycle values so the
// column defaults of the applied migration are exercised.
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
