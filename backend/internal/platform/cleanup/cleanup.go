package cleanup

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNoEligibleJob = errors.New("no eligible cleanup job")

var errExpiredLease = errors.New("cleanup lease expired before the attempt settled")

const (
	StatusQueued  = "queued"
	StatusRunning = "running"

	RecoveryOutcomeRequeued = "requeued"
)

type Job struct {
	ID             uuid.UUID
	DocumentID     uuid.UUID
	StorageKey     string
	Attempt        int
	LeaseToken     uuid.UUID
	LeaseExpiresAt time.Time
}

type Options struct {
	LeaseDuration time.Duration
	BackoffBase   time.Duration
	BackoffMax    time.Duration
}

type RecoveredJob struct {
	ID         uuid.UUID
	DocumentID uuid.UUID
	Attempt    int
	Outcome    string
}

type RecoveryResult struct {
	Requeued int
	Jobs     []RecoveredJob
}

type Repository struct {
	pool    *pgxpool.Pool
	options Options
	jitter  func() float64
}

// NewRepository builds a cleanup job repository over an established connection pool with the configured lease and retry timings.
func NewRepository(pool *pgxpool.Pool, options Options) (*Repository, error) {
	if pool == nil {
		return nil, errors.New("create cleanup job repository: database pool is required")
	}
	if err := validateOptions(options); err != nil {
		return nil, err
	}

	return &Repository{
		pool:    pool,
		options: options,
		jitter:  rand.Float64,
	}, nil
}

// Claim selects up to limit eligible queued cleanup jobs in a short transaction, locks them with FOR UPDATE SKIP LOCKED, moves each to running with an incremented attempt and a fresh lease, and answers ErrNoEligibleJob when none is available; only queued jobs of documents still deleting are eligible.
func (r *Repository) Claim(ctx context.Context, limit int) ([]*Job, error) {
	if limit < 1 {
		return nil, errors.New("claim cleanup jobs: limit must be positive")
	}

	const selectQuery = `SELECT c.id, c.document_id, c.storage_key
		FROM document_cleanup_jobs c
		JOIN documents d ON d.id = c.document_id
		WHERE c.status = 'queued'
		  AND c.available_at <= now()
		  AND d.deletion_status = 'deleting'
		ORDER BY c.available_at, c.id
		LIMIT $1
		FOR UPDATE OF c SKIP LOCKED`
	const leaseQuery = `UPDATE document_cleanup_jobs
		SET status = 'running', attempts = attempts + 1, lease_token = $1,
		    lease_expires_at = now() + make_interval(secs => $2), updated_at = now()
		WHERE id = $3
		RETURNING attempts, lease_token, lease_expires_at`

	var claimed []*Job
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		claimed = nil

		rows, err := tx.Query(ctx, selectQuery, int64(limit))
		if err != nil {
			return fmt.Errorf("query eligible cleanup jobs: %w", err)
		}

		var eligible []*Job
		for rows.Next() {
			job := &Job{}
			if scanErr := rows.Scan(&job.ID, &job.DocumentID, &job.StorageKey); scanErr != nil {
				rows.Close()
				return fmt.Errorf("scan an eligible cleanup job: %w", scanErr)
			}
			eligible = append(eligible, job)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate eligible cleanup jobs: %w", err)
		}
		if len(eligible) == 0 {
			return nil
		}

		for _, job := range eligible {
			if err := tx.QueryRow(ctx, leaseQuery, uuid.New(), r.options.LeaseDuration.Seconds(), job.ID).Scan(
				&job.Attempt, &job.LeaseToken, &job.LeaseExpiresAt,
			); err != nil {
				return fmt.Errorf("lease the cleanup job of document %s: %w", job.DocumentID, err)
			}
		}
		claimed = eligible

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claim cleanup jobs: %w", err)
	}
	if len(claimed) == 0 {
		return nil, fmt.Errorf("claim cleanup jobs: %w", ErrNoEligibleJob)
	}

	return claimed, nil
}

// RecoverExpired claims up to batchSize running cleanup jobs whose leases have expired, clears their leases and requeues them with the retry backoff of the attempt that was consumed.
func (r *Repository) RecoverExpired(ctx context.Context, batchSize int) (RecoveryResult, error) {
	if batchSize < 1 {
		return RecoveryResult{}, errors.New("recover expired cleanup jobs: batch size must be positive")
	}

	const selectQuery = `SELECT id, document_id, attempts
		FROM document_cleanup_jobs
		WHERE status = 'running'
		  AND lease_expires_at <= now()
		ORDER BY lease_expires_at, id
		LIMIT $1
		FOR UPDATE SKIP LOCKED`
	const requeueQuery = `UPDATE document_cleanup_jobs
		SET status = 'queued', available_at = now() + make_interval(secs => $2),
		    last_error = $3, lease_token = NULL, lease_expires_at = NULL, updated_at = now()
		WHERE id = $1 AND status = 'running'`

	type expiredJob struct {
		id         uuid.UUID
		documentID uuid.UUID
		attempts   int
	}

	var result RecoveryResult
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		result = RecoveryResult{}

		rows, err := tx.Query(ctx, selectQuery, int64(batchSize))
		if err != nil {
			return fmt.Errorf("query expired cleanup jobs: %w", err)
		}

		var expired []expiredJob
		for rows.Next() {
			var job expiredJob
			if scanErr := rows.Scan(&job.id, &job.documentID, &job.attempts); scanErr != nil {
				rows.Close()
				return fmt.Errorf("scan an expired cleanup job: %w", scanErr)
			}
			expired = append(expired, job)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate expired cleanup jobs: %w", err)
		}

		for _, job := range expired {
			delay := backoffDelay(r.options.BackoffBase, r.options.BackoffMax, job.attempts, r.jitter())
			if _, err := tx.Exec(ctx, requeueQuery, job.id, delay.Seconds(), recordedError(errExpiredLease)); err != nil {
				return fmt.Errorf("requeue the expired cleanup job of document %s: %w", job.documentID, err)
			}
			result.Requeued++
			result.Jobs = append(result.Jobs, RecoveredJob{
				ID: job.id, DocumentID: job.documentID, Attempt: job.attempts, Outcome: RecoveryOutcomeRequeued,
			})
		}

		return nil
	})
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("recover expired cleanup jobs: %w", err)
	}

	return result, nil
}

// Renew extends the lease of a running cleanup job while the caller still holds it and its document is still deleting, reporting whether the guarded write applied.
func (r *Repository) Renew(ctx context.Context, jobID, leaseToken uuid.UUID) (bool, error) {
	if err := validateLease(jobID, leaseToken); err != nil {
		return false, err
	}

	const query = `UPDATE document_cleanup_jobs c
	   SET lease_expires_at = now() + make_interval(secs => $3), updated_at = now()
	 WHERE c.id = $1 AND c.status = 'running' AND c.lease_token = $2
	   AND EXISTS (SELECT 1 FROM documents d WHERE d.id = c.document_id AND d.deletion_status = 'deleting')`

	applied, err := affectedOne(r.pool.Exec(ctx, query, jobID, leaseToken, r.options.LeaseDuration.Seconds()))
	if err != nil {
		return false, fmt.Errorf("renew the cleanup job %s: %w", jobID, err)
	}

	return applied, nil
}

// Requeue releases the lease of a running cleanup job under its current lease token, records the cause and makes the job available again after the exponential backoff and jitter of the attempt that failed; a caller without the current lease token changes nothing.
func (r *Repository) Requeue(ctx context.Context, jobID, leaseToken uuid.UUID, cause error) (bool, error) {
	if err := validateLease(jobID, leaseToken); err != nil {
		return false, err
	}

	const readQuery = `SELECT attempts
		FROM document_cleanup_jobs
		WHERE id = $1 AND status = 'running' AND lease_token = $2
		FOR UPDATE`
	const updateQuery = `UPDATE document_cleanup_jobs
		SET status = 'queued', available_at = now() + make_interval(secs => $3),
		    last_error = $4, lease_token = NULL, lease_expires_at = NULL, updated_at = now()
		WHERE id = $1 AND status = 'running' AND lease_token = $2`

	var applied bool
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var attempts int
		if err := tx.QueryRow(ctx, readQuery, jobID, leaseToken).Scan(&attempts); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("read the cleanup job %s: %w", jobID, err)
		}

		delay := backoffDelay(r.options.BackoffBase, r.options.BackoffMax, attempts, r.jitter())
		settled, err := affectedOne(tx.Exec(ctx, updateQuery, jobID, leaseToken, delay.Seconds(), recordedError(cause)))
		if err != nil {
			return fmt.Errorf("requeue the cleanup job %s: %w", jobID, err)
		}
		applied = settled

		return nil
	})
	if err != nil {
		return false, fmt.Errorf("requeue the cleanup job %s: %w", jobID, err)
	}

	return applied, nil
}

func validateLease(jobID, leaseToken uuid.UUID) error {
	switch {
	case jobID == uuid.Nil:
		return errors.New("cleanup job id is required")
	case leaseToken == uuid.Nil:
		return errors.New("cleanup lease token is required")
	}

	return nil
}

func validateOptions(options Options) error {
	switch {
	case options.LeaseDuration <= 0:
		return errors.New("cleanup job lease duration must be positive")
	case options.BackoffBase <= 0:
		return errors.New("cleanup job backoff base must be positive")
	case options.BackoffMax <= 0:
		return errors.New("cleanup job backoff maximum must be positive")
	case options.BackoffMax < options.BackoffBase:
		return errors.New("cleanup job backoff maximum must not be shorter than the backoff base")
	}

	return nil
}

func backoffDelay(base, maximum time.Duration, attempt int, jitter float64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}

	delay := base
	for step := 1; step < attempt && delay < maximum; step++ {
		if delay > maximum/2 {
			delay = maximum
			break
		}
		delay *= 2
	}
	if delay > maximum {
		delay = maximum
	}

	jitter = min(max(jitter, 0), 1)
	return time.Duration(float64(delay) * (0.5 + 0.5*jitter))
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
