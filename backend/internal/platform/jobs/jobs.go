package jobs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNoEligibleJob = errors.New("no eligible processing job")

const (
	RecoveryOutcomeRequeued = "requeued"
	RecoveryOutcomeFailed   = "failed"
)

var errExpiredLease = errors.New("processing lease expired before the attempt settled")

type RecoveredJob struct {
	ID         uuid.UUID
	DocumentID uuid.UUID
	Outcome    string
}

type RecoveryResult struct {
	Requeued int
	Failed   int
	Jobs     []RecoveredJob
}

type Job struct {
	ID             uuid.UUID
	DocumentID     uuid.UUID
	UserID         uuid.UUID
	StorageKey     string
	FileExtension  string
	Attempt        int
	LeaseToken     uuid.UUID
	LeaseExpiresAt time.Time
}

type Options struct {
	MaxAttempts      int
	LeaseDuration    time.Duration
	FirstRetryDelay  time.Duration
	SecondRetryDelay time.Duration
}

type Repository struct {
	pool    *pgxpool.Pool
	options Options
}

// NewRepository builds a repository over an established connection pool with the configured timings.
func NewRepository(pool *pgxpool.Pool, options Options) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("create processing job repository: database pool is required")
	}
	if err := validateOptions(options); err != nil {
		return nil, err
	}

	return &Repository{pool: pool, options: options}, nil
}

// Claim selects the earliest eligible queued job in a short transaction, locks it with FOR UPDATE SKIP LOCKED, moves it to running and gives it a lease; ErrNoEligibleJob answers an empty queue.
func (r *Repository) Claim(ctx context.Context) (*Job, error) {
	const claimQuery = `SELECT j.id, j.document_id, d.user_id, d.storage_key, d.file_extension
		FROM processing_jobs j
		JOIN documents d ON d.id = j.document_id
		WHERE j.status = 'queued'
		  AND j.available_at <= now()
		  AND j.attempts < j.max_attempts
		  AND d.upload_status = 'uploaded'
		  AND d.deletion_status = 'active'
		ORDER BY j.available_at, j.id
		LIMIT 1
		FOR UPDATE OF j SKIP LOCKED`
	const leaseQuery = `UPDATE processing_jobs
		SET status = 'running', attempts = attempts + 1, lease_token = $1,
		    lease_expires_at = now() + make_interval(secs => $2), updated_at = now()
		WHERE id = $3
		RETURNING attempts, lease_token, lease_expires_at`

	var claimed *Job
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, claimQuery)
		if err != nil {
			return fmt.Errorf("query an eligible processing job: %w", err)
		}
		if rows.Next() {
			claimed, err = scanEligibleJob(rows)
		}
		rows.Close()
		if closeErr := rows.Err(); closeErr != nil && err == nil {
			err = closeErr
		}
		if err != nil {
			return fmt.Errorf("read an eligible processing job: %w", err)
		}
		if claimed == nil {
			return nil
		}

		if err := tx.QueryRow(ctx, leaseQuery, uuid.New(), r.options.LeaseDuration.Seconds(), claimed.ID).Scan(
			&claimed.Attempt, &claimed.LeaseToken, &claimed.LeaseExpiresAt,
		); err != nil {
			return fmt.Errorf("lease the processing job of document %s: %w", claimed.DocumentID, err)
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claim a processing job: %w", err)
	}
	if claimed == nil {
		return nil, fmt.Errorf("claim a processing job: %w", ErrNoEligibleJob)
	}

	return claimed, nil
}

// RecoverExpired settles running processing jobs whose leases have expired, at most batchSize per call: it requeues a job with attempts remaining after the retry delay of the consumed attempt and marks an exhausted job and its active document failed, always clearing the lease and leaving documents under deletion untouched.
func (r *Repository) RecoverExpired(ctx context.Context, batchSize int) (RecoveryResult, error) {
	if batchSize <= 0 {
		return RecoveryResult{}, errors.New("recover expired processing jobs: batch size must be positive")
	}

	const selectQuery = `SELECT j.id, j.document_id, j.attempts, j.max_attempts
		FROM processing_jobs j
		JOIN documents d ON d.id = j.document_id
		WHERE j.status = 'running'
		  AND j.lease_expires_at <= now()
		  AND d.deletion_status = 'active'
		ORDER BY j.lease_expires_at, j.id
		LIMIT $1
		FOR UPDATE OF j SKIP LOCKED`

	type expiredJob struct {
		id          uuid.UUID
		documentID  uuid.UUID
		attempts    int
		maxAttempts int
	}

	var result RecoveryResult
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		result = RecoveryResult{}

		rows, err := tx.Query(ctx, selectQuery, int64(batchSize))
		if err != nil {
			return fmt.Errorf("query expired processing jobs: %w", err)
		}

		var expired []expiredJob
		for rows.Next() {
			var job expiredJob
			if scanErr := rows.Scan(&job.id, &job.documentID, &job.attempts, &job.maxAttempts); scanErr != nil {
				rows.Close()
				return fmt.Errorf("scan an expired processing job: %w", scanErr)
			}
			expired = append(expired, job)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate expired processing jobs: %w", err)
		}

		for _, job := range expired {
			if job.attempts >= job.maxAttempts {
				if err := r.failJob(ctx, tx, job.documentID, errExpiredLease); err != nil {
					return err
				}
				result.Failed++
				result.Jobs = append(result.Jobs, RecoveredJob{
					ID: job.id, DocumentID: job.documentID, Outcome: RecoveryOutcomeFailed,
				})
				continue
			}
			if err := r.requeueJob(ctx, tx, job.documentID, errExpiredLease, job.attempts); err != nil {
				return err
			}
			result.Requeued++
			result.Jobs = append(result.Jobs, RecoveredJob{
				ID: job.id, DocumentID: job.documentID, Outcome: RecoveryOutcomeRequeued,
			})
		}

		return nil
	})
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("recover expired processing jobs: %w", err)
	}

	return result, nil
}

// Enqueue records the durable processing job of a document, doing nothing when the document already has one so a retried completion cannot enqueue twice; it runs inside the caller's transaction.
func (r *Repository) Enqueue(ctx context.Context, tx pgx.Tx, documentID uuid.UUID) error {
	if documentID == uuid.Nil {
		return errors.New("enqueue processing job: document id is required")
	}

	const query = `INSERT INTO processing_jobs (document_id, max_attempts, status, attempts, available_at)
		VALUES ($1, $2, 'queued', 0, now())
		ON CONFLICT (document_id) DO NOTHING`
	if _, err := tx.Exec(ctx, query, documentID, r.options.MaxAttempts); err != nil {
		return fmt.Errorf("enqueue the processing job of document %s: %w", documentID, err)
	}

	return nil
}

// Renew extends the lease of a running job while the caller still holds it, reporting whether the guarded write applied; a job whose lease moved on is no longer this worker's to run.
func (r *Repository) Renew(ctx context.Context, documentID, leaseToken uuid.UUID) (bool, error) {
	if err := validateLease(documentID, leaseToken); err != nil {
		return false, err
	}

	const query = `UPDATE processing_jobs j
	   SET lease_expires_at = now() + make_interval(secs => $3), updated_at = now()
	 WHERE j.document_id = $1 AND j.status = 'running' AND j.lease_token = $2
	   AND EXISTS (SELECT 1 FROM documents d WHERE d.id = j.document_id AND d.deletion_status = 'active')`

	applied, err := affectedOne(r.pool.Exec(ctx, query, documentID, leaseToken, r.options.LeaseDuration.Seconds()))
	if err != nil {
		return false, fmt.Errorf("renew the processing job of document %s: %w", documentID, err)
	}

	return applied, nil
}

// Complete marks a claimed job completed when the caller still holds its lease, reporting whether the guarded write applied.
func (r *Repository) Complete(ctx context.Context, documentID, leaseToken uuid.UUID) (bool, error) {
	var applied bool
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		settled, err := r.CompleteInTx(ctx, tx, documentID, leaseToken)
		applied = settled

		return err
	})
	if err != nil {
		return false, err
	}

	return applied, nil
}

// CompleteInTx marks a claimed job completed inside the caller's transaction, so a worker that commits a processed document settles its job in the same transaction; it reports whether the guarded write applied.
func (r *Repository) CompleteInTx(ctx context.Context, tx pgx.Tx, documentID, leaseToken uuid.UUID) (bool, error) {
	if err := validateLease(documentID, leaseToken); err != nil {
		return false, err
	}

	const query = `UPDATE processing_jobs j
	   SET status = 'completed', updated_at = now()
	 WHERE j.document_id = $1 AND j.status = 'running' AND j.lease_token = $2
	   AND EXISTS (SELECT 1 FROM documents d WHERE d.id = j.document_id AND d.deletion_status = 'active')`

	applied, err := affectedOne(tx.Exec(ctx, query, documentID, leaseToken))
	if err != nil {
		return false, fmt.Errorf("complete the processing job of document %s: %w", documentID, err)
	}

	return applied, nil
}

// Fail records a failed attempt under the lease that claimed the job: it requeues the job while attempts remain and, once they are exhausted, marks the job and its document failed, always clearing the lease; a caller without the current lease token changes nothing.
func (r *Repository) Fail(ctx context.Context, documentID, leaseToken uuid.UUID, cause error) (bool, error) {
	return r.settleFailure(ctx, documentID, leaseToken, cause, false)
}

// FailPermanently records an attempt retrying cannot resolve under the lease that claimed the job: it marks the job and its document failed immediately without consuming the remaining attempts and clears the lease; a caller without the current lease token changes nothing.
func (r *Repository) FailPermanently(ctx context.Context, documentID, leaseToken uuid.UUID, cause error) (bool, error) {
	return r.settleFailure(ctx, documentID, leaseToken, cause, true)
}

func (r *Repository) settleFailure(ctx context.Context, documentID, leaseToken uuid.UUID, cause error, permanent bool) (bool, error) {
	if err := validateLease(documentID, leaseToken); err != nil {
		return false, err
	}

	const readQuery = `SELECT attempts, max_attempts
		FROM processing_jobs j
		WHERE j.document_id = $1 AND j.status = 'running' AND j.lease_token = $2
		  AND EXISTS (SELECT 1 FROM documents d WHERE d.id = j.document_id AND d.deletion_status = 'active')
		FOR UPDATE OF j`

	var applied bool
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var attempts, maxAttempts int
		if err := tx.QueryRow(ctx, readQuery, documentID, leaseToken).Scan(&attempts, &maxAttempts); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}

			return fmt.Errorf("read the processing job of document %s: %w", documentID, err)
		}
		applied = true

		if permanent || attempts >= maxAttempts {
			return r.failJob(ctx, tx, documentID, cause)
		}

		return r.requeueJob(ctx, tx, documentID, cause, attempts)
	})
	if err != nil {
		return false, fmt.Errorf("fail the processing job of document %s: %w", documentID, err)
	}

	return applied, nil
}

func (r *Repository) requeueJob(ctx context.Context, tx pgx.Tx, documentID uuid.UUID, cause error, attempt int) error {
	const query = `UPDATE processing_jobs
	   SET status = 'queued', available_at = now() + make_interval(secs => $2), last_error = $3,
	       lease_token = NULL, lease_expires_at = NULL, updated_at = now()
	 WHERE document_id = $1 AND status = 'running'`
	if _, err := tx.Exec(ctx, query, documentID, r.retryDelay(attempt).Seconds(), recordedError(cause)); err != nil {
		return fmt.Errorf("requeue the processing job of document %s: %w", documentID, err)
	}

	return nil
}

func (r *Repository) failJob(ctx context.Context, tx pgx.Tx, documentID uuid.UUID, cause error) error {
	const jobQuery = `UPDATE processing_jobs
	   SET status = 'failed', last_error = $2, lease_token = NULL, lease_expires_at = NULL, updated_at = now()
	 WHERE document_id = $1 AND status = 'running'`
	const documentQuery = `UPDATE documents
	   SET processing_status = 'failed', updated_at = now()
	 WHERE id = $1 AND deletion_status = 'active'`

	if _, err := tx.Exec(ctx, jobQuery, documentID, recordedError(cause)); err != nil {
		return fmt.Errorf("mark the processing job of document %s failed: %w", documentID, err)
	}
	if _, err := tx.Exec(ctx, documentQuery, documentID); err != nil {
		return fmt.Errorf("mark document %s processing status failed: %w", documentID, err)
	}

	return nil
}

func (r *Repository) retryDelay(attempt int) time.Duration {
	if attempt > 1 {
		return r.options.SecondRetryDelay
	}

	return r.options.FirstRetryDelay
}

func scanEligibleJob(rows pgx.Rows) (*Job, error) {
	var job Job
	if err := rows.Scan(&job.ID, &job.DocumentID, &job.UserID, &job.StorageKey, &job.FileExtension); err != nil {
		return nil, err
	}

	return &job, nil
}

func validateLease(documentID, leaseToken uuid.UUID) error {
	switch {
	case documentID == uuid.Nil:
		return errors.New("settle processing job: document id is required")
	case leaseToken == uuid.Nil:
		return errors.New("settle processing job: lease token is required")
	}

	return nil
}

func validateOptions(options Options) error {
	switch {
	case options.MaxAttempts < 1:
		return errors.New("processing job max attempts must be positive")
	case options.LeaseDuration <= 0:
		return errors.New("processing job lease duration must be positive")
	case options.FirstRetryDelay <= 0:
		return errors.New("processing job first retry delay must be positive")
	case options.SecondRetryDelay <= 0:
		return errors.New("processing job second retry delay must be positive")
	}

	return nil
}

func recordedError(cause error) any {
	if cause == nil {
		return nil
	}

	message := strings.TrimSpace(cause.Error())
	if message == "" {
		return nil
	}

	return message
}

func affectedOne(tag pgconn.CommandTag, err error) (bool, error) {
	if err != nil {
		return false, err
	}

	return tag.RowsAffected() == 1, nil
}
