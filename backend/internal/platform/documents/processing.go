package documents

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const MaxRetainedDocuments = 5

type ExtractionCompleteFunc func(ctx context.Context, tx pgx.Tx) error

// CompleteExtraction replaces a document's extraction result and moves it into summarization inside one transaction, reporting whether the guarded transition applied; a document another user owns, under deletion, whose upload never settled, that left the extraction lifecycle, or whose processing job lease moved on keeps its content and status.
func (r *Repository) CompleteExtraction(ctx context.Context, userID, documentID, leaseToken uuid.UUID, complete ExtractionCompleteFunc) (bool, error) {
	switch {
	case userID == uuid.Nil:
		return false, errors.New("complete extraction: user id is required")
	case documentID == uuid.Nil:
		return false, errors.New("complete extraction: document id is required")
	case leaseToken == uuid.Nil:
		return false, errors.New("complete extraction: lease token is required")
	case complete == nil:
		return false, errors.New("complete extraction: content write is required")
	}

	const query = `UPDATE documents d
	   SET processing_status = 'summarizing', updated_at = now()
	 WHERE d.id = $1 AND d.user_id = $2 AND d.deletion_status = 'active'
	   AND d.upload_status = 'uploaded' AND d.processing_status IN ('extracting', 'summarizing')
	   AND EXISTS (
	       SELECT 1 FROM processing_jobs j
	        WHERE j.document_id = d.id AND j.status = 'running' AND j.lease_token = $3
	   )`

	var applied bool
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		applied, err = affectedOne(tx.Exec(ctx, query, documentID, userID, leaseToken))
		if err != nil {
			return fmt.Errorf("mark document %s summarizing: %w", documentID, err)
		}
		if !applied {
			return nil
		}

		return complete(ctx, tx)
	})
	if err != nil {
		return false, fmt.Errorf("complete the extraction of document %s: %w", documentID, err)
	}

	return applied, nil
}

// CompleteProcessing marks a summarizing document completed and stamps its completion time inside the caller's transaction, reporting whether the guarded write applied; a document another user owns, under deletion, still extracting, or past the processing lifecycle keeps its status.
func (r *Repository) CompleteProcessing(ctx context.Context, tx pgx.Tx, userID, documentID uuid.UUID) (bool, error) {
	switch {
	case userID == uuid.Nil:
		return false, errors.New("complete processing: user id is required")
	case documentID == uuid.Nil:
		return false, errors.New("complete processing: document id is required")
	}

	const query = `UPDATE documents
	   SET processing_status = 'completed', completed_at = now(), updated_at = now()
	 WHERE id = $1 AND user_id = $2 AND deletion_status = 'active'
	   AND upload_status = 'uploaded' AND processing_status = 'summarizing'`

	applied, err := affectedOne(tx.Exec(ctx, query, documentID, userID))
	if err != nil {
		return false, fmt.Errorf("mark document %s processing status completed: %w", documentID, err)
	}

	return applied, nil
}

// EnforceRetention moves the user's completed documents beyond the retention limit into the deletion lifecycle and records one cleanup job for each, all inside the caller's transaction; it answers how many documents it moved, so a caller can report the pass without counting rows itself.
func (r *Repository) EnforceRetention(ctx context.Context, tx pgx.Tx, userID uuid.UUID, limit int) (int, error) {
	switch {
	case userID == uuid.Nil:
		return 0, errors.New("enforce retention: user id is required")
	case limit < 1:
		return 0, fmt.Errorf("enforce retention: retention limit %d must be positive", limit)
	}

	var locked int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, fmt.Errorf("enforce retention for user %s: %w", userID, ErrNotFound)
		}

		return 0, fmt.Errorf("lock user %s for the retention pass: %w", userID, err)
	}

	const excessQuery = `WITH excess AS (
		SELECT id, storage_key FROM documents
		 WHERE user_id = $1 AND processing_status = 'completed' AND deletion_status = 'active'
		 ORDER BY completed_at DESC, id DESC
		 OFFSET $2
	)
	UPDATE documents d
	   SET deletion_status = 'deleting', updated_at = now()
	  FROM excess
	 WHERE d.id = excess.id
	 RETURNING d.id, excess.storage_key`

	rows, err := tx.Query(ctx, excessQuery, userID, int64(limit))
	if err != nil {
		return 0, fmt.Errorf("select the documents of user %s beyond the retention limit: %w", userID, err)
	}
	defer rows.Close()

	type excess struct {
		documentID uuid.UUID
		storageKey string
	}

	var excesses []excess
	for rows.Next() {
		var document excess
		if err := rows.Scan(&document.documentID, &document.storageKey); err != nil {
			return 0, fmt.Errorf("scan a document of user %s beyond the retention limit: %w", userID, err)
		}
		excesses = append(excesses, document)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate the documents of user %s beyond the retention limit: %w", userID, err)
	}

	const cleanupQuery = `INSERT INTO document_cleanup_jobs (document_id, storage_key)
		VALUES ($1, $2) ON CONFLICT (document_id) DO NOTHING`

	for _, document := range excesses {
		if _, err := tx.Exec(ctx, cleanupQuery, document.documentID, document.storageKey); err != nil {
			return 0, fmt.Errorf("record the cleanup job of document %s: %w", document.documentID, err)
		}
	}

	return len(excesses), nil
}
