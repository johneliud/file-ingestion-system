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

// idleClaimInterval is the pause between two claims of an empty queue, because PostgreSQL LISTEN/NOTIFY is not wired yet and the jobs table stays the source of truth.
const idleClaimInterval = time.Second

// Application is the worker process: it claims processing jobs and runs the extraction pipeline over them until the context is cancelled.
type Application struct {
	logger      *slog.Logger
	pool        *pgxpool.Pool
	jobs        jobQueue
	pipeline    *pipeline
	concurrency int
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

// buildApplication assembles the collaborators the extraction pipeline runs over, so a failed build closes the pool the start already opened.
func buildApplication(dependencies *platformapp.Dependencies, cfg config.WorkerConfig) (*Application, error) {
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

	summaryRepository, err := summaries.NewRepository(dependencies.Pool)
	if err != nil {
		return nil, err
	}

	provider, err := summarization.NewOpenRouterProvider(cfg.Summarization)
	if err != nil {
		return nil, err
	}

	// The token budgets come from the provider configuration; every other engine bound falls back to its documented default.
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
		logger:      dependencies.Logger,
		pool:        dependencies.Pool,
		jobs:        jobRepository,
		pipeline:    extractionPipeline,
		concurrency: cfg.Concurrency,
	}, nil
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

// Run claims and processes jobs until the context is cancelled, then waits for the jobs in flight to settle.
func (a *Application) Run(ctx context.Context) error {
	a.logger.Info("worker application started")

	var running sync.WaitGroup
	for range a.concurrency {
		running.Go(func() {
			a.consume(ctx)
		})
	}
	// In-flight jobs finish or abandon under the cancelled context, so a shutdown leaves no half-written result behind.
	running.Wait()

	a.pool.Close()
	a.logger.Info("worker application stopped")

	return nil
}

// consume runs one pass after another until the context is cancelled: a claimed job is followed straight away by the next claim, while an empty queue or a failed one is retried after the idle pause.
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
			// An empty queue is the documented answer, not a failure an operator has to see.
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

// pause waits out the idle interval, reporting false once the context is cancelled.
func (a *Application) pause(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(idleClaimInterval):
		return true
	}
}
