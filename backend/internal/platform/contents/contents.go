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
	// ErrNotFound reports that the requesting user has no stored extraction result for the requested document.
	ErrNotFound = errors.New("extraction content not found")

	// ErrDocumentNotFound reports that no document with the requested id belongs to the requesting user.
	ErrDocumentNotFound = errors.New("document not found")
)

// maxExtractorLength and maximumPageNumber mirror the widths the extractor and page_number columns can hold, and minimumPageNumber is the lowest value either accepts.
const (
	maxExtractorLength = 64
	maximumPageNumber  = math.MaxInt32
	minimumPageNumber  = 1
)

// Result is one stored extraction result of a document, with its chunks in reading order.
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

// Chunk is one stored chunk of an extraction result, numbered from one in reading order.
type Chunk struct {
	Index          int
	PageNumber     *int
	Text           string
	CharacterCount int
	CreatedAt      time.Time
}

// SaveParams carries what an extractor produced for one document; the caller never supplies counts, the repository numbers the chunks and computes them.
type SaveParams struct {
	Extractor string
	Chunks    []ExtractedChunk
}

// ExtractedChunk is one chunk as the extractor produced it, before the repository numbers it.
type ExtractedChunk struct {
	PageNumber *int
	Text       string
}

// Repository reads and writes extraction results and their chunks, and every statement it issues binds its values as parameters.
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
	if userID == uuid.Nil {
		return errors.New("save extraction result: user id is required")
	}
	if documentID == uuid.Nil {
		return fmt.Errorf("save extraction result for document %s for user %s: %w", documentID, userID, ErrDocumentNotFound)
	}

	result, err := deriveResult(params)
	if err != nil {
		return fmt.Errorf("save extraction result for document %s: %w", documentID, err)
	}

	// Ownership is confirmed before the transaction opens, so a save for another user's document never deletes the rows it holds.
	const ownerQuery = `SELECT 1 FROM documents WHERE id = $1 AND user_id = $2`
	var owned int
	if err := r.pool.QueryRow(ctx, ownerQuery, documentID, userID).Scan(&owned); err != nil {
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

	err = pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, deleteChunksQuery, documentID); err != nil {
			return fmt.Errorf("delete previous chunks of document %s: %w", documentID, err)
		}
		if _, err := tx.Exec(ctx, deleteResultQuery, documentID); err != nil {
			return fmt.Errorf("delete previous extraction result of document %s: %w", documentID, err)
		}
		if _, err := tx.Exec(ctx, insertResultQuery, documentID, result.Extractor, result.PageCount, result.ChunkCount, result.CharacterCount); err != nil {
			return fmt.Errorf("insert extraction result of document %s: %w", documentID, err)
		}

		for _, chunk := range result.Chunks {
			if _, err := tx.Exec(ctx, insertChunkQuery, documentID, chunk.Index, chunk.PageNumber, chunk.Text, chunk.CharacterCount); err != nil {
				return fmt.Errorf("insert chunk %d: %w", chunk.Index, err)
			}
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("save extraction result for document %s: %w", documentID, err)
	}

	return nil
}

// Read returns the stored extraction result of a document with its chunks ordered by chunk_index, and ErrNotFound when the user has no stored result for the document.
func (r *Repository) Read(ctx context.Context, userID, documentID uuid.UUID) (*Result, error) {
	if userID == uuid.Nil || documentID == uuid.Nil {
		return nil, fmt.Errorf("read extraction result of document %s for user %s: %w", documentID, userID, ErrNotFound)
	}

	// One statement keeps the result and its chunks in a single snapshot; the chunk columns are NULL for a result without chunks.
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

// resultRow is one read row: the result columns repeat on every chunk row and the chunk columns are NULL when the result has no chunks.
type resultRow struct {
	Result
	chunkID             *uuid.UUID
	chunkIndex          *int
	chunkPageNumber     *int
	chunkText           *string
	chunkCharacterCount *int
	chunkCreatedAt      *time.Time
}

// chunk returns the stored chunk of the row, or nil when the LEFT JOIN found no chunk.
func (row resultRow) chunk() *Chunk {
	// The chunk id only marks the join, so a NULL id is what separates a zero-chunk result from a stored chunk.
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

// storedResult is the derived row values of one extraction result, computed from the chunks an extractor produced.
type storedResult struct {
	Extractor      string
	PageCount      int
	ChunkCount     int
	CharacterCount int
	Chunks         []storedChunk
}

// storedChunk is one chunk numbered by the repository with the count of characters its text holds.
type storedChunk struct {
	Index          int
	PageNumber     *int
	Text           string
	CharacterCount int
}

// deriveResult numbers the chunks from one in reading order and computes the counts the columns require.
func deriveResult(params SaveParams) (storedResult, error) {
	if err := validateSaveParams(params); err != nil {
		return storedResult{}, err
	}

	result := storedResult{
		Extractor:  params.Extractor,
		ChunkCount: len(params.Chunks),
		Chunks:     make([]storedChunk, 0, len(params.Chunks)),
		// A format without pages and a result without chunks both read as one page, which is the smallest count the column allows.
		PageCount: minimumPageNumber,
	}
	for position, chunk := range params.Chunks {
		characters := utf8.RuneCountInString(chunk.Text)
		result.CharacterCount += characters
		// The highest page number is the number of pages the extractor read, because a page without text still keeps its chunk.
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

// validateSaveParams rejects the values the extraction content columns cannot hold, so a bad result fails before the transaction opens.
func validateSaveParams(params SaveParams) error {
	if params.Extractor == "" {
		return errors.New("extractor is required")
	}
	if utf8.RuneCountInString(params.Extractor) > maxExtractorLength {
		return fmt.Errorf("extractor exceeds %d characters", maxExtractorLength)
	}
	for position, chunk := range params.Chunks {
		// An unvalidated page number would only fail later inside the INTEGER column, after the previous result was already deleted.
		if chunk.PageNumber != nil && (*chunk.PageNumber < minimumPageNumber || *chunk.PageNumber > maximumPageNumber) {
			return fmt.Errorf("chunk %d page number %d is outside the column range", position+1, *chunk.PageNumber)
		}
	}

	return nil
}
