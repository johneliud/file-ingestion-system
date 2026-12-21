package cleanup

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Complete deletes the document and its dependent rows in the approved foreign-key safe order inside one transaction after locking the cleanup job, verifying its lease token and confirming the document is still deleting; it reports whether the guarded deletion applied, so a stale lease holder or a non-deleting document removes nothing.
func (r *Repository) Complete(ctx context.Context, jobID, documentID, leaseToken uuid.UUID) (bool, error) {
	switch {
	case jobID == uuid.Nil:
		return false, errors.New("complete cleanup job: cleanup job id is required")
	case documentID == uuid.Nil:
		return false, errors.New("complete cleanup job: document id is required")
	case leaseToken == uuid.Nil:
		return false, errors.New("complete cleanup job: lease token is required")
	}

	const lockJobQuery = `SELECT document_id, status, lease_token
		FROM document_cleanup_jobs
		WHERE id = $1
		FOR UPDATE`
	const lockDocumentQuery = `SELECT 1
		FROM documents
		WHERE id = $1 AND deletion_status = 'deleting'
		FOR UPDATE`
	const deleteSectionsQuery = `DELETE FROM section_summaries
		WHERE summarization_run_id IN (SELECT id FROM summarization_runs WHERE document_id = $1)`
	const deleteRunsQuery = `DELETE FROM summarization_runs WHERE document_id = $1`
	const deleteSummaryQuery = `DELETE FROM document_summaries WHERE document_id = $1`
	const deleteChunksQuery = `DELETE FROM document_content_chunks WHERE document_id = $1`
	const deleteContentQuery = `DELETE FROM document_contents WHERE document_id = $1`
	const deleteProcessingJobQuery = `DELETE FROM processing_jobs WHERE document_id = $1`
	const deleteCleanupJobQuery = `DELETE FROM document_cleanup_jobs WHERE id = $1 AND document_id = $2`
	const deleteDocumentQuery = `DELETE FROM documents WHERE id = $1 AND deletion_status = 'deleting'`

	var applied bool
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		applied = false

		var storedDocumentID uuid.UUID
		var status string
		var storedLeaseToken *uuid.UUID
		err := tx.QueryRow(ctx, lockJobQuery, jobID).Scan(&storedDocumentID, &status, &storedLeaseToken)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock cleanup job %s: %w", jobID, err)
		}
		if storedDocumentID != documentID || status != StatusRunning || storedLeaseToken == nil || *storedLeaseToken != leaseToken {
			return nil
		}

		var locked int
		err = tx.QueryRow(ctx, lockDocumentQuery, documentID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock deleting document %s: %w", documentID, err)
		}

		for _, statement := range []struct {
			query string
			args  []any
		}{
			{query: deleteSectionsQuery, args: []any{documentID}},
			{query: deleteRunsQuery, args: []any{documentID}},
			{query: deleteSummaryQuery, args: []any{documentID}},
			{query: deleteChunksQuery, args: []any{documentID}},
			{query: deleteContentQuery, args: []any{documentID}},
			{query: deleteProcessingJobQuery, args: []any{documentID}},
		} {
			if _, err := tx.Exec(ctx, statement.query, statement.args...); err != nil {
				return fmt.Errorf("delete dependent rows of document %s: %w", documentID, err)
			}
		}

		removedJob, err := affectedOne(tx.Exec(ctx, deleteCleanupJobQuery, jobID, documentID))
		if err != nil {
			return fmt.Errorf("delete cleanup job %s: %w", jobID, err)
		}
		if !removedJob {
			return fmt.Errorf("delete cleanup job %s: guarded delete did not apply", jobID)
		}

		removedDocument, err := affectedOne(tx.Exec(ctx, deleteDocumentQuery, documentID))
		if err != nil {
			return fmt.Errorf("delete document %s: %w", documentID, err)
		}
		if !removedDocument {
			return fmt.Errorf("delete document %s: guarded delete did not apply", documentID)
		}

		applied = true

		return nil
	})
	if err != nil {
		return false, fmt.Errorf("complete cleanup job %s for document %s: %w", jobID, documentID, err)
	}

	return applied, nil
}
