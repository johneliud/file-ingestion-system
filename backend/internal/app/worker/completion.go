package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

// summaryCompletion commits one summarization result in the single transaction the specification requires: the document, its processing job, its summary row, its run and the retention pass settle together or not at all.
type summaryCompletion struct {
	logger    *slog.Logger
	pool      *pgxpool.Pool
	jobs      *jobs.Repository
	documents *documents.Repository
	summaries *summaries.Repository
	runs      *summaries.RunRepository
	retention int
}

// newSummaryCompletion builds the completion writer over the repositories whose rows the success transaction writes.
func newSummaryCompletion(
	logger *slog.Logger,
	pool *pgxpool.Pool,
	jobRepository *jobs.Repository,
	documentRepository *documents.Repository,
	summaryRepository *summaries.Repository,
	runRepository *summaries.RunRepository,
	retention int,
) (*summaryCompletion, error) {
	switch {
	case logger == nil:
		return nil, errors.New("create summary completion: logger is required")
	case pool == nil:
		return nil, errors.New("create summary completion: database pool is required")
	case jobRepository == nil:
		return nil, errors.New("create summary completion: processing job repository is required")
	case documentRepository == nil:
		return nil, errors.New("create summary completion: document repository is required")
	case summaryRepository == nil:
		return nil, errors.New("create summary completion: summary repository is required")
	case runRepository == nil:
		return nil, errors.New("create summary completion: summarization run repository is required")
	case retention < 1:
		return nil, fmt.Errorf("create summary completion: retention limit %d must be positive", retention)
	}

	return &summaryCompletion{
		logger:    logger,
		pool:      pool,
		jobs:      jobRepository,
		documents: documentRepository,
		summaries: summaryRepository,
		runs:      runRepository,
		retention: retention,
	}, nil
}

// Complete writes the result of one summarization attempt in one transaction, reporting whether every guarded write applied; a document that entered deletion or a lease that moved on leaves the whole transaction rolled back.
func (c summaryCompletion) Complete(ctx context.Context, params completionParams) (bool, error) {
	var applied bool
	err := pgx.BeginTxFunc(ctx, c.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		settled, err := c.complete(ctx, tx, params)
		applied = settled

		return err
	})
	if err != nil {
		return false, err
	}

	return applied, nil
}

// complete is the success transaction itself, mirroring the completion steps the specification lists, and reports whether every guarded write applied.
func (c summaryCompletion) complete(ctx context.Context, tx pgx.Tx, params completionParams) (bool, error) {
	// The document row is locked and confirmed before anything else is written for it.
	documented, err := c.documents.CompleteProcessing(ctx, tx, params.job.UserID, params.job.DocumentID)
	if err != nil {
		return false, fmt.Errorf("mark document %s processing status completed: %w", params.job.DocumentID, err)
	}
	if !documented {
		return false, fmt.Errorf("mark document %s processing status completed: %w", params.job.DocumentID, errDocumentUnavailable)
	}

	// The lease token is the fence, so a worker whose lease moved on settles nothing here.
	completed, err := c.jobs.CompleteInTx(ctx, tx, params.job.DocumentID, params.job.LeaseToken)
	if err != nil {
		return false, fmt.Errorf("mark the processing job of document %s completed: %w", params.job.DocumentID, err)
	}
	if !completed {
		return false, fmt.Errorf("mark the processing job of document %s completed: %w", params.job.DocumentID, errLeaseLost)
	}

	if err := c.summaries.SaveInTx(ctx, tx, params.job.UserID, params.job.DocumentID, summaries.SaveParams{
		Summary:              params.result.Summary,
		Provider:             params.provider,
		Model:                params.result.Model,
		InputTokens:          params.result.InputTokens,
		OutputTokens:         params.result.OutputTokens,
		TotalTokens:          params.result.TotalTokens,
		GenerationDurationMs: params.result.DurationMs,
		Status:               summaries.StatusCompleted,
	}); err != nil {
		return false, fmt.Errorf("save the summary of document %s: %w", params.job.DocumentID, err)
	}

	// A run another attempt already settled is left as it is, because its sections back the sections this attempt reused.
	if err := c.runs.CompleteInTx(ctx, tx, params.result.RunID); err != nil && !errors.Is(err, summaries.ErrRunNotRunning) {
		return false, fmt.Errorf("complete the summarization run of document %s: %w", params.job.DocumentID, err)
	}

	moved, err := c.documents.EnforceRetention(ctx, tx, params.job.UserID, c.retention)
	if err != nil {
		return false, fmt.Errorf("enforce the retention of user %s: %w", params.job.UserID, err)
	}
	if moved > 0 {
		c.logger.Info("retention moved documents into the deletion lifecycle",
			"user_id", params.job.UserID, "document_id", params.job.DocumentID, "documents", moved)
	}

	return true, nil
}
