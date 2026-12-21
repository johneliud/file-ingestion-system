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

var (
	ErrNotFound         = errors.New("document not found")
	ErrUploadInProgress = errors.New("document upload is still in progress")
)

const storageKeyPrefix = "users/"

const (
	markUploadedQuery = `UPDATE documents
	   SET upload_status = 'uploaded', file_size_bytes = $3, sha256 = $4, updated_at = now()
	 WHERE id = $1 AND user_id = $2 AND upload_status = 'uploading'`
	markFailedQuery = `UPDATE documents
	   SET upload_status = 'failed', updated_at = now()
	 WHERE id = $1 AND user_id = $2 AND upload_status = 'uploading'`
)

type Document struct {
	ID               uuid.UUID
	UserID           uuid.UUID
	OriginalFilename string
	StorageKey       string
	MIMEType         string
	FileExtension    string
	FileSizeBytes    int64
	SHA256           string
	UploadStatus     string
	ProcessingStatus string
	DeletionStatus   string
	CompletedAt      *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type CompleteUploadFunc func(ctx context.Context, tx pgx.Tx) error

type ReserveParams struct {
	UserID           uuid.UUID
	OriginalFilename string
	MIMEType         string
	FileExtension    string
	FileSizeBytes    int64
	SHA256           string
}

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

// RequestDeletion moves an owned active document whose upload settled into the deletion lifecycle and records one cleanup job with its stored storage key in the same transaction, reporting whether the transition applied; a document already deleting is an accepted no-op, and a document still uploading is refused with ErrUploadInProgress.
func (r *Repository) RequestDeletion(ctx context.Context, userID, documentID uuid.UUID) (bool, error) {
	switch {
	case userID == uuid.Nil:
		return false, errors.New("request deletion: user id is required")
	case documentID == uuid.Nil:
		return false, errors.New("request deletion: document id is required")
	}

	const readQuery = `SELECT upload_status, deletion_status, storage_key
		FROM documents
		WHERE id = $1 AND user_id = $2
		FOR UPDATE`
	const updateQuery = `UPDATE documents
		SET deletion_status = 'deleting', updated_at = now()
		WHERE id = $1 AND user_id = $2
		  AND deletion_status = 'active'
		  AND upload_status IN ('uploaded', 'failed')`
	const cleanupQuery = `INSERT INTO document_cleanup_jobs (document_id, storage_key)
		VALUES ($1, $2)
		ON CONFLICT (document_id) DO NOTHING`

	var applied bool
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var uploadStatus, deletionStatus, key string
		err := tx.QueryRow(ctx, readQuery, documentID, userID).Scan(&uploadStatus, &deletionStatus, &key)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock document %s: %w", documentID, err)
		}
		switch {
		case deletionStatus == "deleting":
			return nil
		case uploadStatus == "uploading":
			return ErrUploadInProgress
		}

		applied, err = affectedOne(tx.Exec(ctx, updateQuery, documentID, userID))
		if err != nil {
			return fmt.Errorf("mark document %s deleting: %w", documentID, err)
		}
		if !applied {
			return fmt.Errorf("mark document %s deleting: guarded transition did not apply", documentID)
		}
		if _, err := tx.Exec(ctx, cleanupQuery, documentID, key); err != nil {
			return fmt.Errorf("record the cleanup job of document %s: %w", documentID, err)
		}

		return nil
	})
	if err != nil {
		return false, fmt.Errorf("request deletion of document %s: %w", documentID, err)
	}

	return applied, nil
}

// MarkExtracting moves a document into the extraction stage of its processing lifecycle, reporting whether the guarded transition applied; a document another user owns, under deletion, past the extraction stage, or whose processing job lease moved on keeps its status.
func (r *Repository) MarkExtracting(ctx context.Context, userID, documentID, leaseToken uuid.UUID) (bool, error) {
	switch {
	case userID == uuid.Nil:
		return false, errors.New("mark extracting: user id is required")
	case documentID == uuid.Nil:
		return false, errors.New("mark extracting: document id is required")
	case leaseToken == uuid.Nil:
		return false, errors.New("mark extracting: lease token is required")
	}

	const query = `UPDATE documents d
	   SET processing_status = CASE WHEN d.processing_status = 'summarizing' THEN d.processing_status ELSE 'extracting' END,
	       updated_at = now()
	 WHERE d.id = $1 AND d.user_id = $2 AND d.deletion_status = 'active'
	   AND d.upload_status = 'uploaded' AND d.processing_status IN ('pending', 'extracting', 'summarizing')
	   AND EXISTS (
	       SELECT 1 FROM processing_jobs j
	        WHERE j.document_id = d.id AND j.status = 'running' AND j.lease_token = $3
	   )`

	applied, err := affectedOne(r.pool.Exec(ctx, query, documentID, userID, leaseToken))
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

const (
	maxMIMETypeLength      = 127
	maxFileExtensionLength = 10
)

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

func storageKey(userID, documentID uuid.UUID) string {
	return storageKeyPrefix + userID.String() + "/" + documentID.String()
}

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

func affectedOne(tag pgconn.CommandTag, err error) (bool, error) {
	if err != nil {
		return false, err
	}

	return tag.RowsAffected() == 1, nil
}
