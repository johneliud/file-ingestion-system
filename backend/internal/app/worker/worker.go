package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	platformapp "github.com/johneliud/file-ingestion-system/backend/internal/app"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/cleanup"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/contents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/extraction"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarization"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarizer"
)

const idleClaimInterval = time.Second

type jobRecovery interface {
	RecoverExpired(ctx context.Context, batchSize int) (jobs.RecoveryResult, error)
}

type uploadRecovery interface {
	RecoverStaleUploads(ctx context.Context, store storage.ObjectStorage, opts documents.RecoveryOptions) (documents.RecoveryResult, error)
}

type cleanupQueue interface {
	Claim(ctx context.Context, limit int) ([]*cleanup.Job, error)
	RecoverExpired(ctx context.Context, batchSize int) (cleanup.RecoveryResult, error)
}

type recoverySchedule struct {
	interval   time.Duration
	batchSize  int
	staleAfter time.Duration
}

type cleanupSchedule struct {
	concurrency int
	interval    time.Duration
	batchSize   int
}

type Application struct {
	logger         *slog.Logger
	pool           *pgxpool.Pool
	jobs           jobQueue
	pipeline       *pipeline
	concurrency    int
	jobRecovery    jobRecovery
	uploadRecovery uploadRecovery
	store          storage.ObjectStorage
	recovery       recoverySchedule
	cleanup        cleanupQueue
	cleanupRunner  *cleanupRunner
	cleanupPlan    cleanupSchedule
}

func New(ctx context.Context, cfg config.WorkerConfig) (*Application, error) {
	dependencies, err := platformapp.Initialize(ctx, cfg.Shared.Log, cfg.Shared.Database)
	if err != nil {
		return nil, fmt.Errorf("initialize worker application: %w", err)
	}

	application, buildErr := buildApplication(dependencies, cfg)
	if buildErr != nil {
		dependencies.Pool.Close()
		return nil, fmt.Errorf("initialize worker application: %w", buildErr)
	}

	return application, nil
}

func buildApplication(dependencies *platformapp.Dependencies, cfg config.WorkerConfig) (*Application, error) {
	if err := validateWorkerConfig(cfg); err != nil {
		return nil, err
	}

	store, err := storage.NewMinioStore(cfg.Storage)
	if err != nil {
		return nil, err
	}

	engine, err := extraction.NewEngine(extraction.NewPDFExtractor())
	if err != nil {
		return nil, err
	}

	jobRepository, err := jobs.NewRepository(dependencies.Pool, jobs.Options{
		MaxAttempts:      cfg.Shared.Jobs.MaxAttempts,
		LeaseDuration:    cfg.Shared.Jobs.LeaseDuration,
		FirstRetryDelay:  cfg.Shared.Jobs.FirstRetryDelay,
		SecondRetryDelay: cfg.Shared.Jobs.SecondRetryDelay,
	})
	if err != nil {
		return nil, err
	}

	documentRepository, err := documents.NewRepository(dependencies.Pool)
	if err != nil {
		return nil, err
	}

	contentRepository, err := contents.NewRepository(dependencies.Pool)
	if err != nil {
		return nil, err
	}

	runRepository, err := summaries.NewRunRepository(dependencies.Pool)
	if err != nil {
		return nil, err
	}

	cleanupRepository, err := cleanup.NewRepository(dependencies.Pool, cleanup.Options{
		LeaseDuration: cfg.Cleanup.LeaseDuration,
		BackoffBase:   cfg.Cleanup.BackoffBase,
		BackoffMax:    cfg.Cleanup.BackoffMax,
	})
	if err != nil {
		return nil, err
	}

	cleanupExecutor, err := newCleanupRunner(dependencies.Logger, cleanupRepository, store, cfg.Cleanup.LeaseRenewalInterval)
	if err != nil {
		return nil, err
	}

	summaryRepository, err := summaries.NewRepository(dependencies.Pool)
	if err != nil {
		return nil, err
	}

	provider, err := summarization.NewOpenRouterProvider(cfg.Summarization)
	if err != nil {
		return nil, err
	}

	summarizationEngine, err := summarizer.NewEngine(provider, runRepository, summarizer.Config{
		MaxInputTokens:  cfg.Summarization.MaxInputTokens,
		MaxOutputTokens: cfg.Summarization.MaxOutputTokens,
	})
	if err != nil {
		return nil, err
	}

	completion, err := newSummaryCompletion(
		dependencies.Logger,
		dependencies.Pool,
		jobRepository,
		documentRepository,
		summaryRepository,
		runRepository,
		documents.MaxRetainedDocuments,
	)
	if err != nil {
		return nil, err
	}

	extractionPipeline, err := newPipeline(
		dependencies.Logger,
		jobRepository,
		documentRepository,
		contentRepository,
		store,
		engine,
		summarizationStage{
			engine:      summarizationEngine,
			runs:        runRepository,
			completions: completion,
		},
		extraction.Limits{
			MaxBytes: cfg.Extraction.MaxPDFBytes,
			MaxPages: cfg.Extraction.MaxPages,
		},
		cfg.Extraction.Timeout,
		cfg.Shared.Jobs.LeaseRenewalInterval,
	)
	if err != nil {
		return nil, err
	}

	return &Application{
		logger:         dependencies.Logger,
		pool:           dependencies.Pool,
		jobs:           jobRepository,
		pipeline:       extractionPipeline,
		concurrency:    cfg.Concurrency,
		jobRecovery:    jobRepository,
		uploadRecovery: documentRepository,
		store:          store,
		recovery: recoverySchedule{
			interval:   cfg.Shared.Jobs.RecoveryInterval,
			batchSize:  cfg.Shared.Jobs.RecoveryBatchSize,
			staleAfter: cfg.Storage.UploadStaleAfter,
		},
		cleanup:       cleanupRepository,
		cleanupRunner: cleanupExecutor,
		cleanupPlan: cleanupSchedule{
			concurrency: cfg.Cleanup.Concurrency,
			interval:    cfg.Cleanup.RecoveryInterval,
			batchSize:   cfg.Cleanup.RecoveryBatchSize,
		},
	}, nil
}

func validateWorkerConfig(cfg config.WorkerConfig) error {
	switch {
	case cfg.Concurrency < 1:
		return errors.New("worker configuration: concurrency must be positive")
	case cfg.Shared.Jobs.LeaseDuration <= 0:
		return errors.New("worker configuration: lease duration must be positive")
	case cfg.Shared.Jobs.LeaseRenewalInterval <= 0:
		return errors.New("worker configuration: lease renewal interval must be positive")
	case cfg.Shared.Jobs.LeaseRenewalInterval >= cfg.Shared.Jobs.LeaseDuration:
		return errors.New("worker configuration: lease renewal interval must be shorter than lease duration")
	case cfg.Shared.Jobs.RecoveryInterval <= 0:
		return errors.New("worker configuration: recovery interval must be positive")
	case cfg.Shared.Jobs.RecoveryBatchSize < 1:
		return errors.New("worker configuration: recovery batch size must be positive")
	case cfg.Storage.UploadStaleAfter <= 0:
		return errors.New("worker configuration: upload stale after must be positive")
	case cfg.Cleanup.Concurrency < 1:
		return errors.New("worker configuration: cleanup concurrency must be positive")
	case cfg.Cleanup.LeaseDuration <= 0:
		return errors.New("worker configuration: cleanup lease duration must be positive")
	case cfg.Cleanup.LeaseRenewalInterval <= 0:
		return errors.New("worker configuration: cleanup lease renewal interval must be positive")
	case cfg.Cleanup.LeaseRenewalInterval >= cfg.Cleanup.LeaseDuration:
		return errors.New("worker configuration: cleanup lease renewal interval must be shorter than lease duration")
	case cfg.Cleanup.BackoffBase <= 0:
		return errors.New("worker configuration: cleanup backoff base must be positive")
	case cfg.Cleanup.BackoffMax <= 0:
		return errors.New("worker configuration: cleanup backoff maximum must be positive")
	case cfg.Cleanup.BackoffMax < cfg.Cleanup.BackoffBase:
		return errors.New("worker configuration: cleanup backoff maximum must not be shorter than the backoff base")
	case cfg.Cleanup.RecoveryInterval <= 0:
		return errors.New("worker configuration: cleanup recovery interval must be positive")
	case cfg.Cleanup.RecoveryBatchSize < 1:
		return errors.New("worker configuration: cleanup recovery batch size must be positive")
	}

	return nil
}

func (a *Application) Logger() *slog.Logger {
	return a.logger
}

// Close releases the database pool the application owns.
func (a *Application) Close() {
	a.pool.Close()
}

// RunOnce claims at most one eligible job and runs its pipeline, reporting jobs.ErrNoEligibleJob when the queue holds nothing a worker may claim; it is the seam the run loop and the integration tests drive one pass with.
func (a *Application) RunOnce(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("run one worker pass: %w", err)
	}

	job, err := a.jobs.Claim(ctx)
	if err != nil {
		if errors.Is(err, jobs.ErrNoEligibleJob) {
			return err
		}

		return fmt.Errorf("run one worker pass: %w", err)
	}

	a.logger.Info("claimed a processing job",
		"document_id", job.DocumentID, "job_id", job.ID, "attempt", job.Attempt)
	a.pipeline.run(ctx, job)

	return nil
}

// RunCleanupOnce claims at most one eligible cleanup job and runs it, reporting cleanup.ErrNoEligibleJob when the queue holds nothing a worker may claim; it is the seam the run loop and the integration tests drive one cleanup pass with.
func (a *Application) RunCleanupOnce(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("run one cleanup pass: %w", err)
	}
	if a.cleanup == nil || a.cleanupRunner == nil {
		return fmt.Errorf("run one cleanup pass: %w", cleanup.ErrNoEligibleJob)
	}

	jobs, err := a.cleanup.Claim(ctx, 1)
	if err != nil {
		if errors.Is(err, cleanup.ErrNoEligibleJob) {
			return err
		}

		return fmt.Errorf("run one cleanup pass: %w", err)
	}
	for _, job := range jobs {
		a.cleanupRunner.run(ctx, job)
	}

	return nil
}

// Run claims and processes jobs until the context is cancelled, then waits for the jobs in flight, the cleanup in flight and the recovery loops to settle.
func (a *Application) Run(ctx context.Context) error {
	a.logger.Info("worker application started")

	var running sync.WaitGroup
	for range a.concurrency {
		running.Go(func() {
			a.consume(ctx)
		})
	}
	if a.cleanup != nil && a.cleanupRunner != nil && a.cleanupPlan.concurrency > 0 {
		for range a.cleanupPlan.concurrency {
			running.Go(func() {
				a.consumeCleanup(ctx)
			})
		}
	}
	if a.jobRecovery != nil && a.recovery.interval > 0 && a.recovery.batchSize > 0 {
		running.Go(func() {
			a.recoverExpiredJobsLoop(ctx)
		})
	}
	if a.uploadRecovery != nil && a.store != nil && a.recovery.interval > 0 &&
		a.recovery.batchSize > 0 && a.recovery.staleAfter > 0 {
		running.Go(func() {
			a.recoverStaleUploadsLoop(ctx)
		})
	}
	if a.cleanup != nil && a.cleanupPlan.interval > 0 && a.cleanupPlan.batchSize > 0 {
		running.Go(func() {
			a.recoverCleanupJobsLoop(ctx)
		})
	}
	running.Wait()

	a.pool.Close()
	a.logger.Info("worker application stopped")

	return nil
}

func (a *Application) consume(ctx context.Context) {
	for {
		if err := ctx.Err(); err != nil {
			return
		}

		err := a.RunOnce(ctx)
		if err == nil {
			continue
		}
		switch {
		case errors.Is(err, jobs.ErrNoEligibleJob):
		case errors.Is(err, context.Canceled):
			return
		default:
			a.logger.Error("run one worker pass failed", "error", err)
		}

		if !a.pause(ctx) {
			return
		}
	}
}

func (a *Application) pause(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(idleClaimInterval):
		return true
	}
}

func (a *Application) consumeCleanup(ctx context.Context) {
	for {
		if err := ctx.Err(); err != nil {
			return
		}

		err := a.RunCleanupOnce(ctx)
		if err == nil {
			continue
		}
		switch {
		case errors.Is(err, cleanup.ErrNoEligibleJob):
		case errors.Is(err, context.Canceled):
			return
		default:
			a.logger.Error("run one cleanup pass failed", "outcome", cleanupOutcomeUnsettled)
		}

		if !a.pause(ctx) {
			return
		}
	}
}

func (a *Application) recoverCleanupJobsLoop(ctx context.Context) {
	ticker := time.NewTicker(a.cleanupPlan.interval)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}
		a.recoverCleanupJobsOnce(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *Application) recoverCleanupJobsOnce(ctx context.Context) {
	started := time.Now()
	result, err := a.cleanup.RecoverExpired(ctx, a.cleanupPlan.batchSize)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		a.logger.Error("recover expired cleanup jobs failed", "outcome", cleanupOutcomeUnsettled,
			"duration_ms", time.Since(started).Milliseconds())

		return
	}
	for _, job := range result.Jobs {
		a.logger.Warn("expired cleanup job recovered",
			"cleanup_job_id", job.ID,
			"document_id", job.DocumentID,
			"attempt", job.Attempt,
			"outcome", job.Outcome,
			"duration_ms", time.Since(started).Milliseconds())
	}
}

func (a *Application) recoverExpiredJobsLoop(ctx context.Context) {
	ticker := time.NewTicker(a.recovery.interval)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}
		a.recoverExpiredJobsOnce(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *Application) recoverExpiredJobsOnce(ctx context.Context) {
	result, err := a.jobRecovery.RecoverExpired(ctx, a.recovery.batchSize)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		a.logger.Error("recover expired processing jobs failed", "error", err)

		return
	}
	if result.Requeued == 0 && result.Failed == 0 {
		return
	}

	a.logger.Info("recovered expired processing jobs", "requeued", result.Requeued, "failed", result.Failed)
	for _, job := range result.Jobs {
		a.logger.Warn("expired processing job recovered",
			"job_id", job.ID, "document_id", job.DocumentID, "outcome", job.Outcome)
	}
}

func (a *Application) recoverStaleUploadsLoop(ctx context.Context) {
	ticker := time.NewTicker(a.recovery.interval)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}
		a.recoverStaleUploadsOnce(ctx)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *Application) recoverStaleUploadsOnce(ctx context.Context) {
	result, err := a.uploadRecovery.RecoverStaleUploads(ctx, a.store, documents.RecoveryOptions{
		StaleAfter: a.recovery.staleAfter,
		BatchSize:  a.recovery.batchSize,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		a.logger.Error("recover stale uploads failed", "error", err)

		return
	}
	if result.Failed == 0 && result.RemovedObjects == 0 {
		return
	}

	a.logger.Info("recovered stale uploads", "failed", result.Failed, "removed_objects", result.RemovedObjects)
	for _, documentID := range result.FailedDocumentIDs {
		a.logger.Warn("stale upload recovered", "document_id", documentID, "outcome", "failed")
	}
}
