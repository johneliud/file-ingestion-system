package documents

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/validation"
)

// ErrNotFound reports that no document with the requested id belongs to the requesting user.
var ErrNotFound = errors.New("document not found")

// storageKeyPrefix is the prefix every stored document object carries, so a key names its owner without the original filename.
const storageKeyPrefix = "users/"

// markUploadedQuery and markFailedQuery are the two guarded transitions that leave the uploading state, and neither is reachable from a terminal state.
const (
	markUploadedQuery = `UPDATE documents
	   SET upload_status = 'uploaded', file_size_bytes = $3, sha256 = $4, updated_at = now()
	 WHERE id = $1 AND user_id = $2 AND upload_status = 'uploading'`
	markFailedQuery = `UPDATE documents
	   SET upload_status = 'failed', updated_at = now()
	 WHERE id = $1 AND user_id = $2 AND upload_status = 'uploading'`
)

// Document is one row of the approved documents table, whose three lifecycles are tracked by separate constrained columns.
type Document struct {
	ID               uuid.UUID
	UserID           uuid.UUID
	OriginalFilename string
	StorageKey       string
	MIMEType         string
	FileExtension    string
	FileSizeBytes    int64
	SHA256           string
	// UploadStatus is uploading, uploaded or failed, and never returns to uploading once it left it.
	UploadStatus string
	// ProcessingStatus is pending, extracting, summarizing, completed or failed, and stays pending while the upload is not uploaded.
	ProcessingStatus string
	// DeletionStatus is active or deleting, and is independent of both status columns.
	DeletionStatus string
	// CompletedAt is set only when processing_status becomes completed.
	CompletedAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// CompleteUploadFunc is the companion write the upload runs in the same transaction as the guarded upload transition; it runs only when that transition applied.
type CompleteUploadFunc func(ctx context.Context, tx pgx.Tx) error

// ReserveParams carries the metadata a document row is reserved with, before any bytes of the upload are written.
type ReserveParams struct {
	UserID           uuid.UUID
	OriginalFilename string
	MIMEType         string
	FileExtension    string
	// FileSizeBytes is the size the client declared; MarkUploaded records the size that was actually stored.
	FileSizeBytes int64
	// SHA256 is ignored on insert; the column only holds the digest measured once MarkUploaded records it.
	SHA256 string
}

// Repository reads and writes document rows, and every statement it issues binds its values as parameters.
type Repository struct {
	pool *pgxpool.Pool
}

// NewRepository builds a repository over an established connection pool.
func NewRepository(pool *pgxpool.Pool) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("create document repository: database pool is required")
	}

	return &Repository{pool: pool}, nil
}

// Reserve inserts a document row in the uploading state and returns it, so an interrupted upload stays discoverable.
func (r *Repository) Reserve(ctx context.Context, params ReserveParams) (*Document, error) {
	if err := validateReserveParams(params); err != nil {
		return nil, err
	}

	documentID := uuid.New()
	const query = `INSERT INTO documents (
			id, user_id, original_filename, storage_key, mime_type, file_extension,
			file_size_bytes, sha256, upload_status, processing_status, deletion_status
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'uploading', 'pending', 'active')
		RETURNING id, user_id, original_filename, storage_key, mime_type, file_extension,
			file_size_bytes, sha256, upload_status, processing_status, deletion_status,
			completed_at, created_at, updated_at`

	document, err := scanDocument(r.pool.QueryRow(ctx, query,
		documentID,
		params.UserID,
		params.OriginalFilename,
		storageKey(params.UserID, documentID),
		params.MIMEType,
		params.FileExtension,
		params.FileSizeBytes,
		// The digest is unverified until the upload stream is measured and MarkUploaded records it.
		"",
	))
	if err != nil {
		return nil, fmt.Errorf("reserve document: %w", err)
	}

	return document, nil
}

// MarkUploaded moves a reserved upload to uploaded and records what was stored, reporting whether the guarded transition applied so a retry cannot double-apply it.
func (r *Repository) MarkUploaded(ctx context.Context, userID, documentID uuid.UUID, fileSizeBytes int64, digest string) (bool, error) {
	return r.CompleteUpload(ctx, userID, documentID, fileSizeBytes, digest, nil)
}

// CompleteUpload moves a reserved upload to uploaded, records what was stored, and runs the companion write in the same transaction, so a retried completion cannot enqueue twice and a failed companion write never leaves the transition half-settled.
func (r *Repository) CompleteUpload(ctx context.Context, userID, documentID uuid.UUID, fileSizeBytes int64, digest string, complete CompleteUploadFunc) (bool, error) {
	switch {
	case userID == uuid.Nil:
		return false, errors.New("mark uploaded: user id is required")
	case documentID == uuid.Nil:
		return false, errors.New("mark uploaded: document id is required")
	case fileSizeBytes <= 0:
		return false, errors.New("mark uploaded: stored file size must be positive")
	case digest == "":
		return false, errors.New("mark uploaded: stored digest is required")
	}

	var applied bool
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		applied, err = affectedOne(tx.Exec(ctx, markUploadedQuery, documentID, userID, fileSizeBytes, digest))
		if err != nil {
			return fmt.Errorf("mark document %s uploaded: %w", documentID, err)
		}
		if !applied || complete == nil {
			return nil
		}

		return complete(ctx, tx)
	})
	if err != nil {
		return false, fmt.Errorf("complete the upload of document %s: %w", documentID, err)
	}

	return applied, nil
}

// MarkFailed moves a reserved upload to failed, reporting whether the guarded transition applied so a retry cannot double-apply it.
func (r *Repository) MarkFailed(ctx context.Context, userID, documentID uuid.UUID) (bool, error) {
	switch {
	case userID == uuid.Nil:
		return false, errors.New("mark failed: user id is required")
	case documentID == uuid.Nil:
		return false, errors.New("mark failed: document id is required")
	}

	const query = markFailedQuery

	applied, err := affectedOne(r.pool.Exec(ctx, query, documentID, userID))
	if err != nil {
		return false, fmt.Errorf("mark document %s failed: %w", documentID, err)
	}

	return applied, nil
}

// MarkExtracting moves a document into the extraction stage of its processing lifecycle, reporting whether the guarded transition applied; a document another user owns, under deletion, or past the extraction stage keeps its status.
func (r *Repository) MarkExtracting(ctx context.Context, userID, documentID uuid.UUID) (bool, error) {
	switch {
	case userID == uuid.Nil:
		return false, errors.New("mark extracting: user id is required")
	case documentID == uuid.Nil:
		return false, errors.New("mark extracting: document id is required")
	}

	// An attempt that already reached the extraction stage re-enters it, because summarisation has not run yet; an attempt whose document already reached summarisation stays in that stage, because its extraction result is stored and the run resumes. An upload that has not settled stays on the pending placeholder.
	const query = `UPDATE documents
	   SET processing_status = CASE WHEN processing_status = 'summarizing' THEN processing_status ELSE 'extracting' END,
	       updated_at = now()
	 WHERE id = $1 AND user_id = $2 AND deletion_status = 'active'
	   AND upload_status = 'uploaded' AND processing_status IN ('pending', 'extracting', 'summarizing')`

	applied, err := affectedOne(r.pool.Exec(ctx, query, documentID, userID))
	if err != nil {
		return false, fmt.Errorf("mark document %s extracting: %w", documentID, err)
	}

	return applied, nil
}

// GetByID returns the document with the id when it belongs to userID, and ErrNotFound for another user's document.
func (r *Repository) GetByID(ctx context.Context, userID, documentID uuid.UUID) (*Document, error) {
	if userID == uuid.Nil || documentID == uuid.Nil {
		return nil, fmt.Errorf("get document %s for user %s: %w", documentID, userID, ErrNotFound)
	}

	const query = `SELECT id, user_id, original_filename, storage_key, mime_type, file_extension,
			file_size_bytes, sha256, upload_status, processing_status, deletion_status,
			completed_at, created_at, updated_at
		FROM documents
		WHERE id = $1 AND user_id = $2`

	document, err := scanDocument(r.pool.QueryRow(ctx, query, documentID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("get document %s for user %s: %w", documentID, userID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get document %s: %w", documentID, err)
	}

	return document, nil
}

// ListByUser returns all documents belonging to userID with deletion_status = 'active', ordered newest first.
func (r *Repository) ListByUser(ctx context.Context, userID uuid.UUID) ([]*Document, error) {
	if userID == uuid.Nil {
		return nil, errors.New("list documents: user id is required")
	}

	const query = `SELECT id, user_id, original_filename, storage_key, mime_type, file_extension,
			file_size_bytes, sha256, upload_status, processing_status, deletion_status,
			completed_at, created_at, updated_at
		FROM documents
		WHERE user_id = $1 AND deletion_status = 'active'
		ORDER BY created_at DESC`

	rows, err := r.pool.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list documents for user %s: %w", userID, err)
	}
	defer rows.Close()

	var documents []*Document
	for rows.Next() {
		document, err := scanDocument(rows)
		if err != nil {
			return nil, fmt.Errorf("scan document: %w", err)
		}
		documents = append(documents, document)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate documents: %w", err)
	}

	return documents, nil
}

// maxMIMETypeLength and maxFileExtensionLength mirror the VARCHAR widths of mime_type and file_extension.
const (
	maxMIMETypeLength      = 127
	maxFileExtensionLength = 10
)

// validateReserveParams rejects the values the documents columns cannot hold, so a bad reservation fails before it reaches the store.
func validateReserveParams(params ReserveParams) error {
	if params.UserID == uuid.Nil {
		return errors.New("reserve document: user id is required")
	}
	if params.OriginalFilename == "" {
		return errors.New("reserve document: original filename is required")
	}
	if utf8.RuneCountInString(params.OriginalFilename) > validation.MaxFilenameLength {
		return fmt.Errorf("reserve document: original filename exceeds %d characters", validation.MaxFilenameLength)
	}
	if params.MIMEType == "" {
		return errors.New("reserve document: mime type is required")
	}
	if utf8.RuneCountInString(params.MIMEType) > maxMIMETypeLength {
		return fmt.Errorf("reserve document: mime type exceeds %d characters", maxMIMETypeLength)
	}
	if params.FileExtension == "" {
		return errors.New("reserve document: file extension is required")
	}
	if utf8.RuneCountInString(params.FileExtension) > maxFileExtensionLength {
		return fmt.Errorf("reserve document: file extension exceeds %d characters", maxFileExtensionLength)
	}
	if params.FileSizeBytes <= 0 {
		return errors.New("reserve document: file size must be positive")
	}

	return nil
}

// storageKey derives the opaque key an upload's object is stored under from the server-generated identifiers alone.
func storageKey(userID, documentID uuid.UUID) string {
	return storageKeyPrefix + userID.String() + "/" + documentID.String()
}

// scanDocument reads one documents row, whatever query produced it.
func scanDocument(row pgx.Row) (*Document, error) {
	var document Document
	err := row.Scan(
		&document.ID,
		&document.UserID,
		&document.OriginalFilename,
		&document.StorageKey,
		&document.MIMEType,
		&document.FileExtension,
		&document.FileSizeBytes,
		&document.SHA256,
		&document.UploadStatus,
		&document.ProcessingStatus,
		&document.DeletionStatus,
		&document.CompletedAt,
		&document.CreatedAt,
		&document.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	return &document, nil
}

// affectedOne reports whether an UPDATE reached exactly the one row its guard selected.
func affectedOne(tag pgconn.CommandTag, err error) (bool, error) {
	if err != nil {
		return false, err
	}

	return tag.RowsAffected() == 1, nil
}
