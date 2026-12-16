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
	// errDocumentUnavailable reports that a document may no longer be processed, so its result is never written.
	errDocumentUnavailable = errors.New("the document is no longer available for processing")

	// errLeaseLost reports that a guarded write did not apply, because the job's lease moved on or its document left the processing lifecycle.
	errLeaseLost = errors.New("the processing job is no longer leased to this worker")
)

// jobQueue is the slice of the processing job repository the worker claims, renews and settles one job with.
type jobQueue interface {
	Claim(ctx context.Context) (*jobs.Job, error)
	Renew(ctx context.Context, documentID, leaseToken uuid.UUID) (bool, error)
	Fail(ctx context.Context, documentID, leaseToken uuid.UUID, cause error) (bool, error)
}

// documentRepository is the slice of the documents repository the pipeline moves the processing lifecycle of one document with.
type documentRepository interface {
	GetByID(ctx context.Context, userID, documentID uuid.UUID) (*documents.Document, error)
	MarkExtracting(ctx context.Context, userID, documentID uuid.UUID) (bool, error)
	MarkSummarizing(ctx context.Context, userID, documentID uuid.UUID) (bool, error)
}

// contentRepository is the slice of the extraction content repository the pipeline stores one extraction result with and reads its ordered chunks back with.
type contentRepository interface {
	Save(ctx context.Context, userID, documentID uuid.UUID, params contents.SaveParams) error
	Read(ctx context.Context, userID, documentID uuid.UUID) (*contents.Result, error)
}

// extractionEngine is the slice of the extraction engine the pipeline reads one document with.
type extractionEngine interface {
	Extract(ctx context.Context, extension string, reader io.ReaderAt, size int64, limits extraction.Limits) (extraction.Result, error)
}

// summarizationEngine is the slice of the summarization engine the pipeline summarizes one document with.
type summarizationEngine interface {
	Summarize(ctx context.Context, request summarizer.Request) (summarizer.Result, error)
}

// runStore is the slice of the summarization run repository the engine resumes one attempt through and the pipeline settles a permanent failure with.
type runStore interface {
	summarizer.RunStore
	LoadByJob(ctx context.Context, processingJobID uuid.UUID) (*summaries.Run, error)
}

// completionStore commits one summarization result in the single transaction the specification requires, reporting whether the guarded writes applied.
type completionStore interface {
	Complete(ctx context.Context, params completionParams) (bool, error)
}

// completionParams carries the job and the validated result the completion transaction commits.
type completionParams struct {
	job      *jobs.Job
	provider string
	result   summarizer.Result
}

// summarizationStage is the set of collaborators one summarization attempt and its completion run over.
type summarizationStage struct {
	engine      summarizationEngine
	runs        runStore
	completions completionStore
}

// pipeline runs one claimed job through the extraction and summarization pipeline: it reads the stored document, extracts its text, stores the result, summarizes it and settles the job under the lease that claimed it.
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

// newPipeline assembles the pipeline over its collaborators, refusing the configuration that would leave a job unbounded, so a misconfigured worker fails at startup instead of while a job runs.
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

// run executes the pipeline of one claimed job and settles it.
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
	// The lease is held while the work runs, so the renewal stops here rather than reaching into the settle.
	stopRenewal()
	if cause == nil {
		p.logger.Info("processing job completed", append(jobAttributes(job, started), "outcome", "completed")...)

		return
	}
	p.settleFailure(jobContext, job, cause, &leaseLost, started)
}

// persistExtraction moves the document into the extraction stage, reads the stored document, extracts its text and stores the result, committing nothing for a document that stopped being eligible while the work ran.
func (p pipeline) persistExtraction(ctx context.Context, job *jobs.Job) error {
	// The stage is entered before the stored object is read, so every failure the attempt reports starts from the extraction stage the specification reserves it for.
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

// readDocument reads the stored document into memory, refusing one that does not fit the configured byte cap before the extraction library reads any of it.
func (p pipeline) readDocument(ctx context.Context, job *jobs.Job) ([]byte, error) {
	reader, err := p.store.Get(ctx, job.StorageKey)
	if err != nil {
		return nil, fmt.Errorf("read the stored document of document %s: %w", job.DocumentID, err)
	}
	// The read below reports the outcome, so a close failure cannot change it.
	defer func() { _ = reader.Close() }()

	return readBounded(reader, p.limits.MaxBytes)
}

// startExtraction moves the document into the extraction stage, the transition the specification requires before text is extracted.
func (p pipeline) startExtraction(ctx context.Context, job *jobs.Job) error {
	applied, err := p.documents.MarkExtracting(ctx, job.UserID, job.DocumentID)
	if err != nil {
		return fmt.Errorf("mark document %s extracting: %w", job.DocumentID, err)
	}
	// The guarded transition refuses a document that entered deletion, so the pipeline stops before it writes anything for one.
	if !applied {
		return fmt.Errorf("mark document %s extracting: %w", job.DocumentID, errDocumentUnavailable)
	}

	return nil
}

// extractDocument dispatches the document to the extractor its extension names, under a deadline that bounds one extraction so a slow document holds neither the lease nor the concurrency slot forever.
func (p pipeline) extractDocument(ctx context.Context, job *jobs.Job, content []byte) (extraction.Result, error) {
	extractContext, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	result, err := p.extraction.Extract(extractContext, job.FileExtension, bytes.NewReader(content), int64(len(content)), p.limits)
	if err != nil {
		return extraction.Result{}, fmt.Errorf("extract document %s: %w", job.DocumentID, err)
	}

	return result, nil
}

// storeResult stores the extraction result of one document, replacing any previous result transactionally, and moves the document into the summarization stage the specification requires before the stored content is summarized.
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
	// A crash between the save and the transition leaves the document extracting with its content stored, which the next attempt replaces transactionally through the same save.
	return p.startSummarizing(ctx, job)
}

// confirmExtractable re-reads the document under the owner the claim named, so a result is never committed for one that entered deletion or lost its row while the text was extracted.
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

// startSummarizing moves the document into the summarization stage, the transition a stored extraction result earns.
func (p pipeline) startSummarizing(ctx context.Context, job *jobs.Job) error {
	applied, err := p.documents.MarkSummarizing(ctx, job.UserID, job.DocumentID)
	if err != nil {
		return fmt.Errorf("mark document %s summarizing: %w", job.DocumentID, err)
	}
	// The guarded transition refuses a document that entered deletion, so the pipeline stops before it summarizes one.
	if !applied {
		return fmt.Errorf("mark document %s summarizing: %w", job.DocumentID, errDocumentUnavailable)
	}

	return nil
}

// summarizeDocument runs one summarization attempt outside any transaction, because the provider calls of an attempt must not hold a database transaction open, and commits the validated result in the completion transaction.
func (p pipeline) summarizeDocument(ctx context.Context, job *jobs.Job, leaseLost *atomic.Bool) error {
	result, err := p.runSummarization(ctx, job)
	if err != nil {
		return err
	}

	// A worker that lost its lease commits no result, because the guarded writes of the completion transaction would fence it anyway.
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

// runSummarization summarizes the stored content of one document, leaving the sections it produced stored for the attempt that resumes them.
func (p pipeline) runSummarization(ctx context.Context, job *jobs.Job) (summarizer.Result, error) {
	chunks, err := p.loadChunks(ctx, job)
	if err != nil {
		return summarizer.Result{}, err
	}

	// The engine loads the run of the job, or records one, and derives the content fingerprint from the ordered chunks, so a retry resumes the run whose sections still back this content.
	return p.summarization.engine.Summarize(ctx, summarizer.Request{
		DocumentID:      job.DocumentID,
		ProcessingJobID: job.ID,
		Attempt:         job.Attempt,
		Chunks:          chunks,
	})
}

// loadChunks reads the ordered chunks of the stored extraction result the engine summarizes.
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

// settleFailure records a failed attempt: a cause the job can retry is recorded under the lease, and a cause that leaves the job unsettlable abandons it for the recovery pass.
func (p pipeline) settleFailure(ctx context.Context, job *jobs.Job, cause error, leaseLost *atomic.Bool, started time.Time) {
	if abandoned(cause) {
		reason := cause
		if leaseLost.Load() {
			// The lease moved on first, so the cancellation reports why the pipeline stopped.
			reason = errLeaseLost
		}
		p.logger.Warn("processing job abandoned", append(jobAttributes(job, started), "outcome", "abandoned", "reason", reason)...)

		return
	}

	// A failure no retry of the same content can resolve settles the run before the job, so why its stored sections were abandoned is recorded on the run itself.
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

// failureClass names the class of one failed attempt, so the log reports how the pipeline classified it without carrying the provider detail the cause holds.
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

// settleSummarizationRun records a permanent failure on the run of the job, leaving a run that was never recorded or that another settle already closed as it is.
func (p pipeline) settleSummarizationRun(ctx context.Context, job *jobs.Job, cause error) {
	run, err := p.summarization.runs.LoadByJob(ctx, job.ID)
	switch {
	case errors.Is(err, summaries.ErrRunNotFound):
		// The attempt failed before it recorded a run, so there is no run to settle.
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

// renewLease keeps the claimed job leased while the pipeline runs, returning the stop that halts the renewal and waits for it to finish. A renewal that no longer applies means the lease moved on, so it cancels the pipeline and records the loss: nothing the pipeline writes afterwards is committed.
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
					// A transient failure leaves the lease to lapse on its own, so the pipeline carries on.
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

	// The caller stops the renewal once the work is done and once more through its defer, so the stop answers both without closing the channel twice.
	var once sync.Once

	return func() {
		once.Do(func() {
			close(stop)
			<-finished
		})
	}
}

// abandoned reports that a job must be left running without a result, because the worker may no longer settle it: its context was cancelled, its lease moved on, or its document stopped being eligible.
func abandoned(cause error) bool {
	return errors.Is(cause, context.Canceled) || errors.Is(cause, errLeaseLost) || errors.Is(cause, errDocumentUnavailable)
}

// permanentFailure reports that a summarization failure no retry of the same content can resolve, so its run is settled failed instead of left running for a resume.
func permanentFailure(cause error) bool {
	return summarization.IsPermanent(cause) ||
		errors.Is(cause, summarizer.ErrInputOverBudget) ||
		errors.Is(cause, summarizer.ErrTooManySections) ||
		errors.Is(cause, summarizer.ErrEmptyContent) ||
		errors.Is(cause, summarizer.ErrInvalidOutput) ||
		errors.Is(cause, summarizer.ErrContentChanged) ||
		errors.Is(cause, summarizer.ErrStaleSections)
}

// extractorName is the identifier the content row records for the extractor that produced the result, derived from the extension it read.
func extractorName(extension string) string {
	return strings.TrimPrefix(extension, ".")
}

// jobAttributes are the identifiers and timings one job attempt reports, and they never carry document text or user content.
func jobAttributes(job *jobs.Job, started time.Time) []any {
	return []any{
		"document_id", job.DocumentID,
		"job_id", job.ID,
		"attempt", job.Attempt,
		"duration_ms", time.Since(started).Milliseconds(),
	}
}

// summarizationAttributes are the run, model, usage and timings one summarization attempt reports, and they never carry document text, prompts or credentials.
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
	// A provider that reported no count records nothing, because an unknown count is not a zero count.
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

// readBounded reads the stored document into memory, refusing one that does not fit the byte cap so the extraction library never buffers an oversize document.
func readBounded(reader io.Reader, maxBytes int64) ([]byte, error) {
	// The cap admits one byte past it, because a stream that stops at the cap still fits.
	allowed := maxBytes + 1
	if allowed < 0 {
		// A cap at the int64 ceiling cannot be exceeded in memory, so the counter must not wrap around.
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
