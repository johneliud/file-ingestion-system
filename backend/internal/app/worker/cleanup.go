package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/cleanup"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

var (
	errCleanupLeaseLost = errors.New("the cleanup job is no longer leased to this worker")
)

const (
	cleanupOutcomeCompleted = "completed"
	cleanupOutcomeRequeued  = "requeued"
	cleanupOutcomeAbandoned = "abandoned"
	cleanupOutcomeUnsettled = "unsettled"
)

type cleanupJobStore interface {
	Renew(ctx context.Context, jobID, leaseToken uuid.UUID) (bool, error)
	Complete(ctx context.Context, jobID, documentID, leaseToken uuid.UUID) (bool, error)
	Requeue(ctx context.Context, jobID, leaseToken uuid.UUID, cause error) (bool, error)
}

type cleanupRunner struct {
	logger  *slog.Logger
	jobs    cleanupJobStore
	store   storage.ObjectStorage
	renewal time.Duration
}

func newCleanupRunner(logger *slog.Logger, jobs cleanupJobStore, store storage.ObjectStorage, renewal time.Duration) (*cleanupRunner, error) {
	switch {
	case logger == nil:
		return nil, errors.New("worker cleanup runner: logger is required")
	case jobs == nil:
		return nil, errors.New("worker cleanup runner: cleanup job repository is required")
	case store == nil:
		return nil, errors.New("worker cleanup runner: object store is required")
	case renewal <= 0:
		return nil, errors.New("worker cleanup runner: lease renewal interval must be positive")
	}

	return &cleanupRunner{
		logger:  logger,
		jobs:    jobs,
		store:   store,
		renewal: renewal,
	}, nil
}

func (r cleanupRunner) run(ctx context.Context, job *cleanup.Job) {
	started := time.Now()
	jobContext, cancel := context.WithCancel(ctx)
	defer cancel()

	var leaseLost atomic.Bool
	stopRenewal := r.renewLease(jobContext, cancel, job, &leaseLost, started)
	defer stopRenewal()

	cause := r.deleteObject(jobContext, job)
	stopRenewal()

	if cause == nil && leaseLost.Load() {
		cause = errCleanupLeaseLost
	}
	if cause == nil {
		applied, err := r.jobs.Complete(jobContext, job.ID, job.DocumentID, job.LeaseToken)
		switch {
		case err != nil:
			cause = fmt.Errorf("delete document %s: %w", job.DocumentID, err)
		case !applied:
			cause = errCleanupLeaseLost
		}
	}

	switch {
	case cause == nil:
		r.logger.Info("cleanup job completed", cleanupJobAttributes(job, started, cleanupOutcomeCompleted)...)
	case abandonedCleanup(cause):
		r.logger.Warn("cleanup job abandoned", cleanupJobAttributes(job, started, cleanupOutcomeAbandoned)...)
	default:
		r.settleCleanupFailure(jobContext, job, cause, started)
	}
}

func (r cleanupRunner) deleteObject(ctx context.Context, job *cleanup.Job) error {
	err := r.store.Delete(ctx, job.StorageKey)
	if isAbsentObject(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete the stored object of document %s: %w", job.DocumentID, err)
	}

	return nil
}

func (r cleanupRunner) settleCleanupFailure(ctx context.Context, job *cleanup.Job, cause error, started time.Time) {
	applied, err := r.jobs.Requeue(ctx, job.ID, job.LeaseToken, cause)
	switch {
	case err != nil:
		r.logger.Error("settle the cleanup job failure failed", cleanupJobAttributes(job, started, cleanupOutcomeUnsettled)...)
	case !applied:
		r.logger.Warn("cleanup job abandoned", cleanupJobAttributes(job, started, cleanupOutcomeAbandoned)...)
	default:
		r.logger.Warn("cleanup job requeued", cleanupJobAttributes(job, started, cleanupOutcomeRequeued)...)
	}
}

func (r cleanupRunner) renewLease(
	ctx context.Context,
	cancel context.CancelFunc,
	job *cleanup.Job,
	leaseLost *atomic.Bool,
	started time.Time,
) func() {
	stop := make(chan struct{})
	finished := make(chan struct{})

	go func() {
		defer close(finished)
		ticker := time.NewTicker(r.renewal)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				applied, err := r.jobs.Renew(ctx, job.ID, job.LeaseToken)
				switch {
				case err != nil:
					r.logger.Warn("renew the cleanup job lease failed",
						cleanupJobAttributes(job, started, "renewal_failed")...)
				case !applied:
					leaseLost.Store(true)
					cancel()

					return
				}
			}
		}
	}()

	var once sync.Once

	return func() {
		once.Do(func() {
			close(stop)
			<-finished
		})
	}
}

func abandonedCleanup(cause error) bool {
	return errors.Is(cause, context.Canceled) || errors.Is(cause, errCleanupLeaseLost)
}

func isAbsentObject(err error) bool {
	return err == nil || errors.Is(err, storage.ErrObjectNotFound)
}

func cleanupJobAttributes(job *cleanup.Job, started time.Time, outcome string) []any {
	return []any{
		"cleanup_job_id", job.ID,
		"document_id", job.DocumentID,
		"attempt", job.Attempt,
		"outcome", outcome,
		"duration_ms", time.Since(started).Milliseconds(),
	}
}
