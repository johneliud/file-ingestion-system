package contents

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

const (
	integrationMigrationsDir = "../../../migrations"

	placeholderFileHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	rollbackTestLockTimeout = 250 * time.Millisecond
)

func TestSaveStoresTheFirstResultAndReadsItOrdered(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "first-save@example.com")
	documentID := seedDocument(t, pool, userID, "first-save.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks: []ExtractedChunk{
			{PageNumber: pageNumber(1), Text: "page one"},
			{PageNumber: pageNumber(2), Text: ""},
			{PageNumber: pageNumber(3), Text: "page three"},
		},
	}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	result, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if result.DocumentID != documentID {
		t.Errorf("Read() document id = %s, want %s", result.DocumentID, documentID)
	}
	if result.Extractor != "pdf" {
		t.Errorf("Read() extractor = %q, want pdf", result.Extractor)
	}
	if result.PageCount != 3 || result.ChunkCount != 3 || result.CharacterCount != 18 {
		t.Errorf("Read() counts = (pages %d, chunks %d, characters %d), want (3, 3, 18)",
			result.PageCount, result.ChunkCount, result.CharacterCount)
	}
	if result.CreatedAt.IsZero() || result.UpdatedAt.IsZero() {
		t.Errorf("Read() timestamps = (%v, %v), want both set", result.CreatedAt, result.UpdatedAt)
	}

	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "page one", CharacterCount: 8},
		{Index: 2, PageNumber: pageNumber(2), Text: "", CharacterCount: 0},
		{Index: 3, PageNumber: pageNumber(3), Text: "page three", CharacterCount: 10},
	}
	assertStoredResultChunks(t, result.Chunks, want)

	if rows := countResultRows(t, pool, documentID); rows != 1 {
		t.Errorf("stored result rows = %d, want 1", rows)
	}
	if got := chunkIndexes(t, pool, documentID); !equalInts(got, []int{1, 2, 3}) {
		t.Errorf("stored chunk indexes = %v, want [1 2 3]", got)
	}
}

func TestSaveStoresTextWithSQLMetacharactersVerbatim(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "metacharacters@example.com")
	documentID := seedDocument(t, pool, userID, "metacharacters.pdf")
	ctx := context.Background()

	text := `quarterly "report" 100%; DROP TABLE document_content_chunks; --`
	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks:    []ExtractedChunk{{PageNumber: pageNumber(1), Text: text}},
	}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	result, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if len(result.Chunks) != 1 || result.Chunks[0].Text != text {
		t.Fatalf("Read() chunks = %+v, want one chunk with the text verbatim", result.Chunks)
	}
	if rows := countChunkRows(t, pool, documentID); rows != 1 {
		t.Errorf("stored chunk rows = %d, want 1 (no statement was executed from the chunk text)", rows)
	}
}

func TestSaveReplacesThePreviousResultOnARetry(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "retry@example.com")
	documentID := seedDocument(t, pool, userID, "retry.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks: []ExtractedChunk{
			{PageNumber: pageNumber(1), Text: "alpha"},
			{PageNumber: pageNumber(2), Text: "beta"},
			{PageNumber: pageNumber(3), Text: "gamma"},
		},
	}); err != nil {
		t.Fatalf("Save() first error = %v", err)
	}

	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks: []ExtractedChunk{
			{PageNumber: pageNumber(1), Text: "delta"},
			{PageNumber: pageNumber(2), Text: "epsilon"},
		},
	}); err != nil {
		t.Fatalf("Save() retry error = %v", err)
	}

	if rows := countResultRows(t, pool, documentID); rows != 1 {
		t.Errorf("stored result rows = %d, want 1 after the retry", rows)
	}
	if got := chunkIndexes(t, pool, documentID); !equalInts(got, []int{1, 2}) {
		t.Errorf("stored chunk indexes = %v, want exactly [1 2] after the retry", got)
	}
	if rows := countChunkRows(t, pool, documentID); rows != 2 {
		t.Errorf("stored chunk rows = %d, want 2 after the retry", rows)
	}

	result, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if result.PageCount != 2 || result.ChunkCount != 2 || result.CharacterCount != 12 {
		t.Errorf("Read() counts = (pages %d, chunks %d, characters %d), want (2, 2, 12)",
			result.PageCount, result.ChunkCount, result.CharacterCount)
	}
	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "delta", CharacterCount: 5},
		{Index: 2, PageNumber: pageNumber(2), Text: "epsilon", CharacterCount: 7},
	}
	assertStoredResultChunks(t, result.Chunks, want)
}

func TestSaveInTxReplacesTheResultInsideTheCallerTransaction(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "save-in-tx@example.com")
	documentID := seedDocument(t, pool, userID, "save-in-tx.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks: []ExtractedChunk{
			{PageNumber: pageNumber(1), Text: "alpha"},
			{PageNumber: pageNumber(2), Text: "beta"},
			{PageNumber: pageNumber(3), Text: "gamma"},
		},
	}); err != nil {
		t.Fatalf("Save() first error = %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin() error = %v", err)
	}
	if err := repository.SaveInTx(ctx, tx, userID, documentID, SaveParams{
		Extractor: "txt",
		Chunks:    []ExtractedChunk{{Text: "replacement"}},
	}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("SaveInTx() error = %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit() error = %v", err)
	}

	result, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() after the committed SaveInTx() error = %v", err)
	}
	if result.Extractor != "txt" || result.PageCount != 1 || result.ChunkCount != 1 || result.CharacterCount != 11 {
		t.Errorf("Read() result = (%q, %d, %d, %d), want (txt, 1, 1, 11)",
			result.Extractor, result.PageCount, result.ChunkCount, result.CharacterCount)
	}
	want := []Chunk{{Index: 1, PageNumber: nil, Text: "replacement", CharacterCount: 11}}
	assertStoredResultChunks(t, result.Chunks, want)
	if got := chunkIndexes(t, pool, documentID); !equalInts(got, []int{1}) {
		t.Errorf("stored chunk indexes = %v, want [1]", got)
	}
}

func TestSaveInTxRollsBackWithTheOuterTransaction(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "save-in-tx-rollback@example.com")
	documentID := seedDocument(t, pool, userID, "save-in-tx-rollback.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks: []ExtractedChunk{
			{PageNumber: pageNumber(1), Text: "alpha"},
			{PageNumber: pageNumber(2), Text: "beta"},
			{PageNumber: pageNumber(3), Text: "gamma"},
		},
	}); err != nil {
		t.Fatalf("Save() first error = %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin() error = %v", err)
	}
	if err := repository.SaveInTx(ctx, tx, userID, documentID, SaveParams{
		Extractor: "txt",
		Chunks:    []ExtractedChunk{{Text: "replacement"}},
	}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("SaveInTx() error = %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback() error = %v", err)
	}

	result, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() after the rolled back SaveInTx() error = %v", err)
	}
	if result.Extractor != "pdf" || result.PageCount != 3 || result.ChunkCount != 3 || result.CharacterCount != 14 {
		t.Errorf("Read() result = (%q, %d, %d, %d), want the previous (pdf, 3, 3, 14)",
			result.Extractor, result.PageCount, result.ChunkCount, result.CharacterCount)
	}
	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "alpha", CharacterCount: 5},
		{Index: 2, PageNumber: pageNumber(2), Text: "beta", CharacterCount: 4},
		{Index: 3, PageNumber: pageNumber(3), Text: "gamma", CharacterCount: 5},
	}
	assertStoredResultChunks(t, result.Chunks, want)
	if got := chunkIndexes(t, pool, documentID); !equalInts(got, []int{1, 2, 3}) {
		t.Errorf("stored chunk indexes = %v, want [1 2 3]", got)
	}
}

func TestSaveRollsBackWhenTheTransactionFails(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "rollback@example.com")
	documentID := seedDocument(t, pool, userID, "rollback.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks: []ExtractedChunk{
			{PageNumber: pageNumber(1), Text: "alpha"},
			{PageNumber: pageNumber(2), Text: "beta"},
			{PageNumber: pageNumber(3), Text: "gamma"},
		},
	}); err != nil {
		t.Fatalf("Save() first error = %v", err)
	}

	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin locking transaction error = %v", err)
	}
	var locked int
	if err := blocker.QueryRow(ctx, "SELECT 1 FROM document_contents WHERE document_id = $1 FOR UPDATE", documentID).Scan(&locked); err != nil {
		if rollbackErr := blocker.Rollback(ctx); rollbackErr != nil {
			t.Errorf("roll back locking transaction error = %v", rollbackErr)
		}
		t.Fatalf("lock the stored result row error = %v", err)
	}

	timeout, cancel := context.WithTimeout(ctx, rollbackTestLockTimeout)
	defer cancel()
	saveErr := repository.Save(timeout, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks:    []ExtractedChunk{{PageNumber: pageNumber(1), Text: "replacement"}},
	})
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("release the stored result row error = %v", err)
	}
	if saveErr == nil {
		t.Fatal("Save() error = nil, want the blocked replacement to fail")
	}

	result, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() after the failed save error = %v", err)
	}
	if result.PageCount != 3 || result.ChunkCount != 3 || result.CharacterCount != 14 {
		t.Errorf("Read() counts = (pages %d, chunks %d, characters %d), want the previous (3, 3, 14)",
			result.PageCount, result.ChunkCount, result.CharacterCount)
	}
	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "alpha", CharacterCount: 5},
		{Index: 2, PageNumber: pageNumber(2), Text: "beta", CharacterCount: 4},
		{Index: 3, PageNumber: pageNumber(3), Text: "gamma", CharacterCount: 5},
	}
	assertStoredResultChunks(t, result.Chunks, want)
}

func TestSaveStoresAResultWithoutChunks(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "text-free@example.com")
	documentID := seedDocument(t, pool, userID, "text-free.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, SaveParams{Extractor: "pdf"}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	result, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if result.PageCount != 1 || result.ChunkCount != 0 || result.CharacterCount != 0 {
		t.Errorf("Read() counts = (pages %d, chunks %d, characters %d), want (1, 0, 0)",
			result.PageCount, result.ChunkCount, result.CharacterCount)
	}
	if len(result.Chunks) != 0 {
		t.Errorf("Read() chunks = %+v, want none", result.Chunks)
	}
	if rows := countChunkRows(t, pool, documentID); rows != 0 {
		t.Errorf("stored chunk rows = %d, want 0", rows)
	}
}

func TestSaveStoresAPageLessChunkWithANullPageNumber(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "page-less@example.com")
	documentID := seedDocument(t, pool, userID, "page-less.txt")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "txt",
		Chunks:    []ExtractedChunk{{Text: "plain text"}, {Text: "second chunk"}},
	}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	result, err := repository.Read(ctx, userID, documentID)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if result.PageCount != 1 {
		t.Errorf("Read() page count = %d, want 1", result.PageCount)
	}
	want := []Chunk{
		{Index: 1, PageNumber: nil, Text: "plain text", CharacterCount: 10},
		{Index: 2, PageNumber: nil, Text: "second chunk", CharacterCount: 12},
	}
	assertStoredResultChunks(t, result.Chunks, want)

	var pageless int
	if err := pool.QueryRow(
		ctx,
		"SELECT count(*) FROM document_content_chunks WHERE document_id = $1 AND page_number IS NULL",
		documentID,
	).Scan(&pageless); err != nil {
		t.Fatalf("count page-less chunks error = %v", err)
	}
	if pageless != 2 {
		t.Errorf("chunk rows with a NULL page number = %d, want 2", pageless)
	}
}

func TestStoredChunksStartAtOne(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "boundary@example.com")
	documentID := seedDocument(t, pool, userID, "boundary.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks: []ExtractedChunk{
			{PageNumber: pageNumber(1), Text: "alpha"},
			{PageNumber: pageNumber(2), Text: "beta"},
		},
	}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	if got := chunkIndexes(t, pool, documentID); !equalInts(got, []int{1, 2}) {
		t.Errorf("stored chunk indexes = %v, want the repository to number the first chunk at one", got)
	}

	if _, err := pool.Exec(
		ctx,
		`INSERT INTO document_content_chunks (document_id, chunk_index, page_number, text, character_count)
		 VALUES ($1, 0, 1, 'zero', 4)`,
		documentID,
	); !isCheckViolation(err) {
		t.Errorf("insert chunk with chunk_index 0 error = %v, want a check constraint violation", err)
	}
}

func TestReadAndSaveScopeToTheOwningUser(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "content-owner@example.com")
	otherID := seedUser(t, pool, "content-other@example.com")
	documentID := seedDocument(t, pool, ownerID, "private.pdf")
	ctx := context.Background()

	if err := repository.Save(ctx, ownerID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks:    []ExtractedChunk{{PageNumber: pageNumber(1), Text: "alpha"}},
	}); err != nil {
		t.Fatalf("Save() for the owner error = %v", err)
	}

	if _, err := repository.Read(ctx, otherID, documentID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read() for another user error = %v, want contents.ErrNotFound", err)
	}
	if err := repository.Save(ctx, otherID, documentID, SaveParams{
		Extractor: "pdf",
		Chunks:    []ExtractedChunk{{PageNumber: pageNumber(1), Text: "replacement"}},
	}); !errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("Save() for another user error = %v, want contents.ErrDocumentNotFound", err)
	}

	result, err := repository.Read(ctx, ownerID, documentID)
	if err != nil {
		t.Fatalf("Read() for the owner error = %v", err)
	}
	if len(result.Chunks) != 1 || result.Chunks[0].Text != "alpha" {
		t.Errorf("Read() chunks = %+v, want the owner's result left untouched", result.Chunks)
	}
}

func TestSaveRejectsAnUnknownDocument(t *testing.T) {
	pool := newContentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "unknown-document@example.com")
	ctx := context.Background()

	if err := repository.Save(ctx, userID, uuid.New(), SaveParams{
		Extractor: "pdf",
		Chunks:    []ExtractedChunk{{PageNumber: pageNumber(1), Text: "orphan"}},
	}); !errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("Save() for an unknown document error = %v, want contents.ErrDocumentNotFound", err)
	}
	if rows := countChunkRows(t, pool, uuid.New()); rows != 0 {
		t.Errorf("stored chunk rows = %d, want none after a rejected save", rows)
	}
	if _, err := repository.Read(ctx, userID, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read() for an unknown document error = %v, want contents.ErrNotFound", err)
	}
}

func newTestRepository(t *testing.T, pool *pgxpool.Pool) *Repository {
	t.Helper()

	repository, err := NewRepository(pool)
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}

	return repository
}

func newContentTestPool(t *testing.T) *pgxpool.Pool {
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

	name := "content_repository_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create content repository test database %s error = %v", name, err)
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
		dropContentTestDatabase(t, baseURL, name)
	})

	applyContentMigrations(t, pool)

	return pool
}

func dropContentTestDatabase(t *testing.T, baseURL, name string) {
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
	if _, err := pool.Exec(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Errorf("drop test database %s error = %v", name, err)
	}
}

func applyContentMigrations(t *testing.T, pool *pgxpool.Pool) {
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

func seedDocument(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, filename string) uuid.UUID {
	t.Helper()

	id := uuid.New()
	const insertSQL = `INSERT INTO documents (id, user_id, original_filename, storage_key, mime_type, file_extension, file_size_bytes, sha256)
		VALUES ($1, $2, $3, $4, 'application/pdf', 'pdf', 2048, $5)`
	if _, err := pool.Exec(context.Background(), insertSQL, id, userID, filename, "extraction/"+filename, placeholderFileHash); err != nil {
		t.Fatalf("insert document error = %v", err)
	}

	return id
}

func countResultRows(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) int {
	t.Helper()

	return countRows(t, pool, "SELECT count(*) FROM document_contents WHERE document_id = $1", documentID)
}

func countChunkRows(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) int {
	t.Helper()

	return countRows(t, pool, "SELECT count(*) FROM document_content_chunks WHERE document_id = $1", documentID)
}

func chunkIndexes(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) []int {
	t.Helper()

	rows, err := pool.Query(
		context.Background(),
		"SELECT chunk_index FROM document_content_chunks WHERE document_id = $1 ORDER BY chunk_index",
		documentID,
	)
	if err != nil {
		t.Fatalf("read chunk indexes error = %v", err)
	}
	defer rows.Close()

	var indexes []int
	for rows.Next() {
		var index int
		if err := rows.Scan(&index); err != nil {
			t.Fatalf("scan chunk index error = %v", err)
		}
		indexes = append(indexes, index)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate chunk indexes error = %v", err)
	}

	return indexes
}

func countRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()

	var rows int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&rows); err != nil {
		t.Fatalf("count rows error = %v", err)
	}

	return rows
}

func assertStoredResultChunks(t *testing.T, got []Chunk, want []Chunk) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("chunks = %d, want %d", len(got), len(want))
	}
	for i, wantChunk := range want {
		if got[i].Index != wantChunk.Index || got[i].Text != wantChunk.Text || got[i].CharacterCount != wantChunk.CharacterCount {
			t.Errorf("chunk at position %d = %+v, want index %d, text %q, %d characters",
				i, got[i], wantChunk.Index, wantChunk.Text, wantChunk.CharacterCount)
		}
		if got[i].CreatedAt.IsZero() {
			t.Errorf("chunk at position %d created at = %v, want it set", i, got[i].CreatedAt)
		}
		switch {
		case wantChunk.PageNumber == nil && got[i].PageNumber != nil:
			t.Errorf("chunk at position %d page number = %d, want none", i, *got[i].PageNumber)
		case wantChunk.PageNumber != nil && got[i].PageNumber == nil:
			t.Errorf("chunk at position %d page number = none, want %d", i, *wantChunk.PageNumber)
		case wantChunk.PageNumber != nil && *got[i].PageNumber != *wantChunk.PageNumber:
			t.Errorf("chunk at position %d page number = %d, want %d", i, *got[i].PageNumber, *wantChunk.PageNumber)
		}
	}
}

func isCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514"
}

func equalInts(got, want []int) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}

	return true
}
