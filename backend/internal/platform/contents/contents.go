package contents

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound = errors.New("extraction content not found")

	ErrDocumentNotFound = errors.New("document not found")
)

const (
	maxExtractorLength = 64
	maximumPageNumber  = math.MaxInt32
	minimumPageNumber  = 1
)

type Result struct {
	DocumentID     uuid.UUID
	Extractor      string
	PageCount      int
	ChunkCount     int
	CharacterCount int
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Chunks         []Chunk
}

type Chunk struct {
	Index          int
	PageNumber     *int
	Text           string
	CharacterCount int
	CreatedAt      time.Time
}

type SaveParams struct {
	Extractor string
	Chunks    []ExtractedChunk
}

type ExtractedChunk struct {
	PageNumber *int
	Text       string
}

type Repository struct {
	pool *pgxpool.Pool
}

// NewRepository builds a repository over an established connection pool.
func NewRepository(pool *pgxpool.Pool) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("create extraction content repository: database pool is required")
	}

	return &Repository{pool: pool}, nil
}

// Save stores a document's extraction result and its chunks, replacing any previous result transactionally so a retry can never leave duplicate or partial chunks.
func (r *Repository) Save(ctx context.Context, userID, documentID uuid.UUID, params SaveParams) error {
	if err := validateSaveTarget(userID, documentID); err != nil {
		return err
	}

	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return r.SaveInTx(ctx, tx, userID, documentID, params)
	})
}

// SaveInTx stores a document's extraction result and its chunks inside the caller's transaction, replacing any previous result atomically with the caller's other writes and scoping the replacement to the owning user.
func (r *Repository) SaveInTx(ctx context.Context, tx pgx.Tx, userID, documentID uuid.UUID, params SaveParams) error {
	if err := validateSaveTarget(userID, documentID); err != nil {
		return err
	}
	if tx == nil {
		return errors.New("save extraction result: transaction is required")
	}

	result, err := deriveResult(params)
	if err != nil {
		return fmt.Errorf("save extraction result for document %s: %w", documentID, err)
	}

	const ownerQuery = `SELECT 1 FROM documents WHERE id = $1 AND user_id = $2`
	var owned int
	if err := tx.QueryRow(ctx, ownerQuery, documentID, userID).Scan(&owned); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("save extraction result for document %s for user %s: %w", documentID, userID, ErrDocumentNotFound)
		}
		return fmt.Errorf("read the owner of document %s: %w", documentID, err)
	}

	const deleteChunksQuery = `DELETE FROM document_content_chunks WHERE document_id = $1`
	const deleteResultQuery = `DELETE FROM document_contents WHERE document_id = $1`
	const insertResultQuery = `INSERT INTO document_contents (document_id, extractor, page_count, chunk_count, character_count)
		VALUES ($1, $2, $3, $4, $5)`
	const insertChunkQuery = `INSERT INTO document_content_chunks (document_id, chunk_index, page_number, text, character_count)
		VALUES ($1, $2, $3, $4, $5)`

	if _, err := tx.Exec(ctx, deleteChunksQuery, documentID); err != nil {
		return fmt.Errorf("save extraction result for document %s: delete previous chunks: %w", documentID, err)
	}
	if _, err := tx.Exec(ctx, deleteResultQuery, documentID); err != nil {
		return fmt.Errorf("save extraction result for document %s: delete previous result: %w", documentID, err)
	}
	if _, err := tx.Exec(ctx, insertResultQuery, documentID, result.Extractor, result.PageCount, result.ChunkCount, result.CharacterCount); err != nil {
		return fmt.Errorf("save extraction result for document %s: insert extraction result: %w", documentID, err)
	}

	for _, chunk := range result.Chunks {
		if _, err := tx.Exec(ctx, insertChunkQuery, documentID, chunk.Index, chunk.PageNumber, chunk.Text, chunk.CharacterCount); err != nil {
			return fmt.Errorf("save extraction result for document %s: insert chunk %d: %w", documentID, chunk.Index, err)
		}
	}

	return nil
}

func validateSaveTarget(userID, documentID uuid.UUID) error {
	if userID == uuid.Nil {
		return errors.New("save extraction result: user id is required")
	}
	if documentID == uuid.Nil {
		return fmt.Errorf("save extraction result for document %s for user %s: %w", documentID, userID, ErrDocumentNotFound)
	}

	return nil
}

// Read returns the stored extraction result of a document with its chunks ordered by chunk_index, and ErrNotFound when the user has no stored result for the document.
func (r *Repository) Read(ctx context.Context, userID, documentID uuid.UUID) (*Result, error) {
	if userID == uuid.Nil || documentID == uuid.Nil {
		return nil, fmt.Errorf("read extraction result of document %s for user %s: %w", documentID, userID, ErrNotFound)
	}

	const query = `SELECT c.document_id, c.extractor, c.page_count, c.chunk_count, c.character_count, c.created_at, c.updated_at,
			ch.id, ch.chunk_index, ch.page_number, ch.text, ch.character_count, ch.created_at
		FROM document_contents c
		LEFT JOIN document_content_chunks ch ON ch.document_id = c.document_id
		WHERE c.document_id = $1 AND c.document_id IN (SELECT id FROM documents WHERE user_id = $2)
		ORDER BY ch.chunk_index`

	rows, err := r.pool.Query(ctx, query, documentID, userID)
	if err != nil {
		return nil, fmt.Errorf("read extraction result of document %s for user %s: %w", documentID, userID, err)
	}
	defer rows.Close()

	var result *Result
	for rows.Next() {
		var row resultRow
		if err := rows.Scan(
			&row.DocumentID, &row.Extractor, &row.PageCount, &row.ChunkCount, &row.CharacterCount, &row.CreatedAt, &row.UpdatedAt,
			&row.chunkID, &row.chunkIndex, &row.chunkPageNumber, &row.chunkText, &row.chunkCharacterCount, &row.chunkCreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan extraction result of document %s: %w", documentID, err)
		}
		if result == nil {
			result = &row.Result
		}
		if chunk := row.chunk(); chunk != nil {
			result.Chunks = append(result.Chunks, *chunk)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate extraction result of document %s: %w", documentID, err)
	}
	if result == nil {
		return nil, fmt.Errorf("read extraction result of document %s for user %s: %w", documentID, userID, ErrNotFound)
	}

	return result, nil
}

type resultRow struct {
	Result
	chunkID             *uuid.UUID
	chunkIndex          *int
	chunkPageNumber     *int
	chunkText           *string
	chunkCharacterCount *int
	chunkCreatedAt      *time.Time
}

func (row resultRow) chunk() *Chunk {
	if row.chunkID == nil {
		return nil
	}

	return &Chunk{
		Index:          *row.chunkIndex,
		PageNumber:     row.chunkPageNumber,
		Text:           *row.chunkText,
		CharacterCount: *row.chunkCharacterCount,
		CreatedAt:      *row.chunkCreatedAt,
	}
}

type storedResult struct {
	Extractor      string
	PageCount      int
	ChunkCount     int
	CharacterCount int
	Chunks         []storedChunk
}

type storedChunk struct {
	Index          int
	PageNumber     *int
	Text           string
	CharacterCount int
}

func deriveResult(params SaveParams) (storedResult, error) {
	if err := validateSaveParams(params); err != nil {
		return storedResult{}, err
	}

	result := storedResult{
		Extractor:  params.Extractor,
		ChunkCount: len(params.Chunks),
		Chunks:     make([]storedChunk, 0, len(params.Chunks)),
		PageCount:  minimumPageNumber,
	}
	for position, chunk := range params.Chunks {
		characters := utf8.RuneCountInString(chunk.Text)
		result.CharacterCount += characters
		if chunk.PageNumber != nil && *chunk.PageNumber > result.PageCount {
			result.PageCount = *chunk.PageNumber
		}

		result.Chunks = append(result.Chunks, storedChunk{
			Index:          position + 1,
			PageNumber:     chunk.PageNumber,
			Text:           chunk.Text,
			CharacterCount: characters,
		})
	}

	return result, nil
}

func validateSaveParams(params SaveParams) error {
	if params.Extractor == "" {
		return errors.New("extractor is required")
	}
	if utf8.RuneCountInString(params.Extractor) > maxExtractorLength {
		return fmt.Errorf("extractor exceeds %d characters", maxExtractorLength)
	}
	for position, chunk := range params.Chunks {
		if chunk.PageNumber != nil && (*chunk.PageNumber < minimumPageNumber || *chunk.PageNumber > maximumPageNumber) {
			return fmt.Errorf("chunk %d page number %d is outside the column range", position+1, *chunk.PageNumber)
		}
	}

	return nil
}
