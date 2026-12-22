package documents

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

type RecoveryOptions struct {
	StaleAfter time.Duration
	BatchSize  int
}

type RecoveryResult struct {
	Failed            int
	RemovedObjects    int
	FailedDocumentIDs []uuid.UUID
}

// RecoverStaleUploads abandons uploads that stayed in uploading past the staleness threshold, confirming each against the store and deleting any object it still holds.
func (r *Repository) RecoverStaleUploads(ctx context.Context, store storage.ObjectStorage, opts RecoveryOptions) (RecoveryResult, error) {
	switch {
	case store == nil:
		return RecoveryResult{}, errors.New("recover stale uploads: object store is required")
	case opts.StaleAfter <= 0:
		return RecoveryResult{}, errors.New("recover stale uploads: stale after must be positive")
	case opts.BatchSize <= 0:
		return RecoveryResult{}, errors.New("recover stale uploads: batch size must be positive")
	}

	uploads, err := r.claimStaleUploads(ctx, opts)
	if err != nil {
		return RecoveryResult{}, err
	}

	var result RecoveryResult
	for _, upload := range uploads {
		outcome, err := abandonStaleUpload(ctx, store, r.MarkFailed, upload)
		if err != nil {
			return result, fmt.Errorf("recover stale uploads: %w", err)
		}
		if outcome.DeletedObject {
			result.RemovedObjects++
		}
		if outcome.MarkedFailed {
			result.Failed++
			result.FailedDocumentIDs = append(result.FailedDocumentIDs, upload.documentID)
		}
	}

	return result, nil
}

func (r *Repository) claimStaleUploads(ctx context.Context, opts RecoveryOptions) ([]staleUpload, error) {
	const query = `SELECT id, user_id, storage_key
		FROM documents
		WHERE upload_status = 'uploading'
		  AND deletion_status = 'active'
		  AND created_at < now() - make_interval(secs => $1)
		ORDER BY created_at
		LIMIT $2
		FOR UPDATE SKIP LOCKED`

	var uploads []staleUpload
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, opts.StaleAfter.Seconds(), int64(opts.BatchSize))
		if err != nil {
			return fmt.Errorf("query stale uploads: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var upload staleUpload
			if err := rows.Scan(&upload.documentID, &upload.userID, &upload.storageKey); err != nil {
				return fmt.Errorf("scan stale upload: %w", err)
			}
			uploads = append(uploads, upload)
		}

		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("claim stale uploads: %w", err)
	}

	return uploads, nil
}

type staleUpload struct {
	documentID uuid.UUID
	userID     uuid.UUID
	storageKey string
}

type staleUploadOutcome struct {
	DeletedObject bool
	MarkedFailed  bool
}

type failUploadFunc func(ctx context.Context, userID, documentID uuid.UUID) (bool, error)

func abandonStaleUpload(ctx context.Context, store storage.ObjectStorage, markFailed failUploadFunc, upload staleUpload) (staleUploadOutcome, error) {
	exists, err := store.Exists(ctx, upload.storageKey)
	if err != nil {
		return staleUploadOutcome{}, fmt.Errorf("confirm object of document %s: %w", upload.documentID, err)
	}

	var outcome staleUploadOutcome
	if exists {
		if err := store.Delete(ctx, upload.storageKey); err != nil {
			return staleUploadOutcome{}, fmt.Errorf("delete object of document %s: %w", upload.documentID, err)
		}
		outcome.DeletedObject = true
	}

	marked, err := markFailed(ctx, upload.userID, upload.documentID)
	if err != nil {
		return outcome, fmt.Errorf("mark document %s failed: %w", upload.documentID, err)
	}
	outcome.MarkedFailed = marked

	return outcome, nil
}
