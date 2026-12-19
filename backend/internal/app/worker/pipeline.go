package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/contents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/extraction"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarization"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarizer"
)

var (
	errDocumentUnavailable = errors.New("the document is no longer available for processing")

	errLeaseLost = errors.New("the processing job is no longer leased to this worker")
)

type jobQueue interface {
	Claim(ctx context.Context) (*jobs.Job, error)
	Renew(ctx context.Context, documentID, leaseToken uuid.UUID) (bool, error)
	Fail(ctx context.Context, documentID, leaseToken uuid.UUID, cause error) (bool, error)
}

type documentRepository interface {
	GetByID(ctx context.Context, userID, documentID uuid.UUID) (*documents.Document, error)
	MarkExtracting(ctx context.Context, userID, documentID uuid.UUID) (bool, error)
	MarkSummarizing(ctx context.Context, userID, documentID uuid.UUID) (bool, error)
}

type contentRepository interface {
	Save(ctx context.Context, userID, documentID uuid.UUID, params contents.SaveParams) error
	Read(ctx context.Context, userID, documentID uuid.UUID) (*contents.Result, error)
}

type extractionEngine interface {
	Extract(ctx context.Context, extension string, reader io.ReaderAt, size int64, limits extraction.Limits) (extraction.Result, error)
}

type summarizationEngine interface {
	Summarize(ctx context.Context, request summarizer.Request) (summarizer.Result, error)
}

type runStore interface {
	summarizer.RunStore
	LoadByJob(ctx context.Context, processingJobID uuid.UUID) (*summaries.Run, error)
}

type completionStore interface {
	Complete(ctx context.Context, params completionParams) (bool, error)
}

type completionParams struct {
	job      *jobs.Job
	provider string
	result   summarizer.Result
}

type summarizationStage struct {
	engine      summarizationEngine
	runs        runStore
	completions completionStore
}

type pipeline struct {
	logger        *slog.Logger
	jobs          jobQueue
	documents     documentRepository
	contents      contentRepository
	store         storage.ObjectStorage
	extraction    extractionEngine
	summarization summarizationStage
	limits        extraction.Limits
	timeout       time.Duration
	renewal       time.Duration
}

func newPipeline(
	logger *slog.Logger,
	jobs jobQueue,
	documents documentRepository,
	contents contentRepository,
	store storage.ObjectStorage,
	extraction extractionEngine,
	summarization summarizationStage,
	limits extraction.Limits,
	timeout, renewal time.Duration,
) (*pipeline, error) {
	switch {
	case logger == nil:
		return nil, errors.New("worker extraction pipeline: logger is required")
	case jobs == nil:
		return nil, errors.New("worker extraction pipeline: job repository is required")
	case documents == nil:
		return nil, errors.New("worker extraction pipeline: document repository is required")
	case contents == nil:
		return nil, errors.New("worker extraction pipeline: content repository is required")
	case store == nil:
		return nil, errors.New("worker extraction pipeline: object store is required")
	case extraction == nil:
		return nil, errors.New("worker extraction pipeline: extraction engine is required")
	case summarization.engine == nil:
		return nil, errors.New("worker extraction pipeline: summarization engine is required")
	case summarization.runs == nil:
		return nil, errors.New("worker extraction pipeline: summarization run repository is required")
	case summarization.completions == nil:
		return nil, errors.New("worker extraction pipeline: summary completion writer is required")
	case limits.MaxBytes <= 0:
		return nil, errors.New("worker extraction pipeline: maximum bytes must be positive")
	case limits.MaxPages <= 0:
		return nil, errors.New("worker extraction pipeline: maximum pages must be positive")
	case timeout <= 0:
		return nil, errors.New("worker extraction pipeline: extraction timeout must be positive")
	case renewal <= 0:
		return nil, errors.New("worker extraction pipeline: lease renewal interval must be positive")
	}

	return &pipeline{
		logger:        logger,
		jobs:          jobs,
		documents:     documents,
		contents:      contents,
		store:         store,
		extraction:    extraction,
		summarization: summarization,
		limits:        limits,
		timeout:       timeout,
		renewal:       renewal,
	}, nil
}

func (p pipeline) run(ctx context.Context, job *jobs.Job) {
	started := time.Now()
	jobContext, cancel := context.WithCancel(ctx)
	defer cancel()

	var leaseLost atomic.Bool
	stopRenewal := p.renewLease(jobContext, cancel, job, &leaseLost)
	defer stopRenewal()

	cause := p.persistExtraction(jobContext, job)
	if cause == nil {
		cause = p.summarizeDocument(jobContext, job, &leaseLost)
	}
	stopRenewal()
	if cause == nil {
		p.logger.Info("processing job completed", append(jobAttributes(job, started), "outcome", "completed")...)

		return
	}
	p.settleFailure(jobContext, job, cause, &leaseLost, started)
}

func (p pipeline) persistExtraction(ctx context.Context, job *jobs.Job) error {
	if err := p.startExtraction(ctx, job); err != nil {
		return err
	}

	content, err := p.readDocument(ctx, job)
	if err != nil {
		return err
	}

	result, err := p.extractDocument(ctx, job, content)
	if err != nil {
		return err
	}

	return p.storeResult(ctx, job, result)
}

func (p pipeline) readDocument(ctx context.Context, job *jobs.Job) ([]byte, error) {
	reader, err := p.store.Get(ctx, job.StorageKey)
	if err != nil {
		return nil, fmt.Errorf("read the stored document of document %s: %w", job.DocumentID, err)
	}
	defer func() { _ = reader.Close() }()

	return readBounded(reader, p.limits.MaxBytes)
}

func (p pipeline) startExtraction(ctx context.Context, job *jobs.Job) error {
	applied, err := p.documents.MarkExtracting(ctx, job.UserID, job.DocumentID)
	if err != nil {
		return fmt.Errorf("mark document %s extracting: %w", job.DocumentID, err)
	}
	if !applied {
		return fmt.Errorf("mark document %s extracting: %w", job.DocumentID, errDocumentUnavailable)
	}

	return nil
}

func (p pipeline) extractDocument(ctx context.Context, job *jobs.Job, content []byte) (extraction.Result, error) {
	extractContext, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	result, err := p.extraction.Extract(extractContext, job.FileExtension, bytes.NewReader(content), int64(len(content)), p.limits)
	if err != nil {
		return extraction.Result{}, fmt.Errorf("extract document %s: %w", job.DocumentID, err)
	}

	return result, nil
}

func (p pipeline) storeResult(ctx context.Context, job *jobs.Job, result extraction.Result) error {
	if err := p.confirmExtractable(ctx, job); err != nil {
		return err
	}

	chunks := make([]contents.ExtractedChunk, 0, len(result.Chunks))
	for _, chunk := range result.Chunks {
		chunks = append(chunks, contents.ExtractedChunk{PageNumber: chunk.PageNumber, Text: chunk.Text})
	}

	if err := p.contents.Save(ctx, job.UserID, job.DocumentID, contents.SaveParams{
		Extractor: extractorName(job.FileExtension),
		Chunks:    chunks,
	}); err != nil {
		return fmt.Errorf("save the extraction result of document %s: %w", job.DocumentID, err)
	}
	return p.startSummarizing(ctx, job)
}

func (p pipeline) confirmExtractable(ctx context.Context, job *jobs.Job) error {
	document, err := p.documents.GetByID(ctx, job.UserID, job.DocumentID)
	switch {
	case errors.Is(err, documents.ErrNotFound):
		return fmt.Errorf("read document %s before storing its result: %w", job.DocumentID, errDocumentUnavailable)
	case err != nil:
		return fmt.Errorf("read document %s before storing its result: %w", job.DocumentID, err)
	case document.DeletionStatus != "active":
		return fmt.Errorf("read document %s before storing its result: deletion status %q: %w", job.DocumentID, document.DeletionStatus, errDocumentUnavailable)
	}

	return nil
}

func (p pipeline) startSummarizing(ctx context.Context, job *jobs.Job) error {
	applied, err := p.documents.MarkSummarizing(ctx, job.UserID, job.DocumentID)
	if err != nil {
		return fmt.Errorf("mark document %s summarizing: %w", job.DocumentID, err)
	}
	if !applied {
		return fmt.Errorf("mark document %s summarizing: %w", job.DocumentID, errDocumentUnavailable)
	}

	return nil
}

func (p pipeline) summarizeDocument(ctx context.Context, job *jobs.Job, leaseLost *atomic.Bool) error {
	result, err := p.runSummarization(ctx, job)
	if err != nil {
		return err
	}

	if leaseLost.Load() {
		return fmt.Errorf("summarize document %s: %w", job.DocumentID, errLeaseLost)
	}

	applied, err := p.summarization.completions.Complete(ctx, completionParams{
		job:      job,
		provider: summarization.ProviderName,
		result:   result,
	})
	switch {
	case err != nil:
		return fmt.Errorf("commit the summary of document %s: %w", job.DocumentID, err)
	case !applied:
		return fmt.Errorf("commit the summary of document %s: %w", job.DocumentID, errLeaseLost)
	}

	p.logger.Info("document summarized", summarizationAttributes(job, result)...)

	return nil
}

func (p pipeline) runSummarization(ctx context.Context, job *jobs.Job) (summarizer.Result, error) {
	chunks, err := p.loadChunks(ctx, job)
	if err != nil {
		return summarizer.Result{}, err
	}

	return p.summarization.engine.Summarize(ctx, summarizer.Request{
		DocumentID:      job.DocumentID,
		ProcessingJobID: job.ID,
		Attempt:         job.Attempt,
		Chunks:          chunks,
	})
}

func (p pipeline) loadChunks(ctx context.Context, job *jobs.Job) ([]summarizer.Chunk, error) {
	result, err := p.contents.Read(ctx, job.UserID, job.DocumentID)
	switch {
	case errors.Is(err, contents.ErrNotFound), errors.Is(err, contents.ErrDocumentNotFound):
		return nil, fmt.Errorf("read the extraction result of document %s: %w", job.DocumentID, errDocumentUnavailable)
	case err != nil:
		return nil, fmt.Errorf("read the extraction result of document %s: %w", job.DocumentID, err)
	}

	chunks := make([]summarizer.Chunk, 0, len(result.Chunks))
	for _, chunk := range result.Chunks {
		chunks = append(chunks, summarizer.Chunk{Index: chunk.Index, PageNumber: chunk.PageNumber, Text: chunk.Text})
	}

	return chunks, nil
}

func (p pipeline) settleFailure(ctx context.Context, job *jobs.Job, cause error, leaseLost *atomic.Bool, started time.Time) {
	if abandoned(cause) {
		reason := cause
		if leaseLost.Load() {
			reason = errLeaseLost
		}
		p.logger.Warn("processing job abandoned", append(jobAttributes(job, started), "outcome", "abandoned", "reason", reason)...)

		return
	}

	if permanentFailure(cause) {
		p.settleSummarizationRun(ctx, job, cause)
	}

	applied, err := p.jobs.Fail(ctx, job.DocumentID, job.LeaseToken, cause)
	switch {
	case err != nil:
		p.logger.Error("record the failure of the processing job failed", append(jobAttributes(job, started), "outcome", "unsettled", "error", err)...)
	case !applied:
		p.logger.Warn("processing job abandoned", append(jobAttributes(job, started), "outcome", "abandoned", "reason", errLeaseLost)...)
	default:
		p.logger.Warn("processing job failed",
			append(jobAttributes(job, started), "outcome", "failed", "error_class", failureClass(cause), "error", cause)...)
	}
}

func failureClass(cause error) string {
	switch {
	case permanentFailure(cause):
		return "permanent"
	case summarization.IsRetryable(cause):
		return "retryable"
	default:
		return "unclassified"
	}
}

func (p pipeline) settleSummarizationRun(ctx context.Context, job *jobs.Job, cause error) {
	run, err := p.summarization.runs.LoadByJob(ctx, job.ID)
	switch {
	case errors.Is(err, summaries.ErrRunNotFound):
		return
	case err != nil:
		p.logger.Error("load the summarization run of the processing job failed",
			"document_id", job.DocumentID, "job_id", job.ID, "attempt", job.Attempt, "error", err)

		return
	}

	if err := p.summarization.runs.Fail(ctx, run.ID, cause); err != nil && !errors.Is(err, summaries.ErrRunNotRunning) {
		p.logger.Error("settle the summarization run failed",
			"document_id", job.DocumentID, "job_id", job.ID, "attempt", job.Attempt, "run_id", run.ID, "error", err)
	}
}

func (p pipeline) renewLease(ctx context.Context, cancel context.CancelFunc, job *jobs.Job, leaseLost *atomic.Bool) func() {
	stop := make(chan struct{})
	finished := make(chan struct{})

	go func() {
		defer close(finished)
		ticker := time.NewTicker(p.renewal)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				applied, err := p.jobs.Renew(ctx, job.DocumentID, job.LeaseToken)
				switch {
				case err != nil:
					p.logger.Warn("renew the processing job lease failed",
						"document_id", job.DocumentID, "job_id", job.ID, "error", err)
				case !applied:
					p.logger.Warn("the processing job lease is no longer held",
						"document_id", job.DocumentID, "job_id", job.ID, "attempt", job.Attempt)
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

func abandoned(cause error) bool {
	return errors.Is(cause, context.Canceled) || errors.Is(cause, errLeaseLost) || errors.Is(cause, errDocumentUnavailable)
}

func permanentFailure(cause error) bool {
	return summarization.IsPermanent(cause) ||
		errors.Is(cause, summarizer.ErrInputOverBudget) ||
		errors.Is(cause, summarizer.ErrTooManySections) ||
		errors.Is(cause, summarizer.ErrEmptyContent) ||
		errors.Is(cause, summarizer.ErrInvalidOutput) ||
		errors.Is(cause, summarizer.ErrContentChanged) ||
		errors.Is(cause, summarizer.ErrStaleSections)
}

func extractorName(extension string) string {
	return strings.TrimPrefix(extension, ".")
}

func jobAttributes(job *jobs.Job, started time.Time) []any {
	return []any{
		"document_id", job.DocumentID,
		"job_id", job.ID,
		"attempt", job.Attempt,
		"duration_ms", time.Since(started).Milliseconds(),
	}
}

func summarizationAttributes(job *jobs.Job, result summarizer.Result) []any {
	attributes := []any{
		"document_id", job.DocumentID,
		"job_id", job.ID,
		"attempt", job.Attempt,
		"run_id", result.RunID,
		"model", result.Model,
		"sections", result.Sections,
		"reused_sections", result.ReusedSections,
		"duration_ms", result.DurationMs,
	}
	if result.InputTokens != nil {
		attributes = append(attributes, "input_tokens", *result.InputTokens)
	}
	if result.OutputTokens != nil {
		attributes = append(attributes, "output_tokens", *result.OutputTokens)
	}
	if result.TotalTokens != nil {
		attributes = append(attributes, "total_tokens", *result.TotalTokens)
	}

	return attributes
}

func readBounded(reader io.Reader, maxBytes int64) ([]byte, error) {
	allowed := maxBytes + 1
	if allowed < 0 {
		allowed = math.MaxInt64
	}

	content, err := io.ReadAll(io.LimitReader(reader, allowed))
	if err != nil {
		return nil, fmt.Errorf("read the stored document: %w", err)
	}
	if int64(len(content)) > maxBytes {
		return nil, fmt.Errorf("read the stored document: %d bytes exceed the %d-byte limit: %w",
			len(content), maxBytes, extraction.ErrSizeExceeded)
	}

	return content, nil
}
