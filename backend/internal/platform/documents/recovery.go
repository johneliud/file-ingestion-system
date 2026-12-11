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

// RecoveryOptions bounds a pass over uploads that never left the uploading state.
type RecoveryOptions struct {
	// StaleAfter is the age after which an uploading upload is abandoned; it comes from config.StorageConfig.UploadStaleAfter.
	StaleAfter time.Duration
	// BatchSize caps the rows one pass inspects.
	BatchSize int
}

// RecoveryResult reports what a pass did, so a caller can log progress without counting rows itself.
type RecoveryResult struct {
	// Failed is the number of rows the pass moved to failed.
	Failed int
	// RemovedObjects is the number of objects the pass deleted from the store.
	RemovedObjects int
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
		}
	}

	return result, nil
}

// claimStaleUploads selects and locks a bounded batch of stale uploading rows, so concurrent passes do not abandon the same upload twice.
func (r *Repository) claimStaleUploads(ctx context.Context, opts RecoveryOptions) ([]staleUpload, error) {
	// A document under deletion must keep its status columns untouched, so a pass only ever claims active rows.
	// The staleness cutoff is evaluated by the database clock that also stamps created_at, so a skewed application host cannot abandon a live upload.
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

// staleUpload is a row a recovery pass may abandon.
type staleUpload struct {
	documentID uuid.UUID
	userID     uuid.UUID
	storageKey string
}

// staleUploadOutcome reports what the recovery decision did to one stale row.
type staleUploadOutcome struct {
	// DeletedObject records that the store held an object and it was removed.
	DeletedObject bool
	// MarkedFailed records that the guarded transition applied.
	MarkedFailed bool
}

// failUploadFunc marks a reserved upload failed; it reports whether the guarded transition applied.
type failUploadFunc func(ctx context.Context, userID, documentID uuid.UUID) (bool, error)

// abandonStaleUpload applies the recovery decision to one stale row: confirm the object against the store, delete it when it is present, and mark the row failed.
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
