package summaries

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrRunNotFound reports that no summarization run exists for the requested job or run id.
	ErrRunNotFound = errors.New("summarization run not found")

	// ErrRunNotRunning reports that a run no longer accepts writes because it already completed or failed.
	ErrRunNotRunning = errors.New("summarization run is not running")

	// ErrSectionOutOfOrder reports that a section cannot be appended because its index is not the next contiguous one for the run.
	ErrSectionOutOfOrder = errors.New("section index is not the next contiguous index for the run")
)

// statusRunning and statusFailed are the remaining run statuses, and StatusCompleted is shared with the summary row.
const (
	statusRunning = "running"
	statusFailed  = "failed"
)

const (
	// runColumns lists the run row columns every run statement selects.
	runColumns = `id, document_id, processing_job_id, attempt, status, content_fingerprint,
	started_at, completed_at, error_message, created_at, updated_at`

	// sectionColumns lists the section row columns every section statement selects.
	sectionColumns = `id, summarization_run_id, section_index, source_chunk_indices, summary_text,
	input_tokens, output_tokens, created_at`
)

// Run is one stored summarization_runs row: one summarization attempt of a processing job.
type Run struct {
	ID                 uuid.UUID
	DocumentID         uuid.UUID
	ProcessingJobID    uuid.UUID
	Attempt            int
	Status             string
	ContentFingerprint string
	StartedAt          time.Time
	CompletedAt        *time.Time
	ErrorMessage       *string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// SectionSummary is one stored section_summaries row: the summary of one section of a run.
type SectionSummary struct {
	ID                 uuid.UUID
	RunID              uuid.UUID
	SectionIndex       int
	SourceChunkIndices []int32
	SummaryText        string
	InputTokens        *int32
	OutputTokens       *int32
	CreatedAt          time.Time
}

// CreateRunParams carries what a new summarization run records before any section is appended.
type CreateRunParams struct {
	DocumentID         uuid.UUID
	ProcessingJobID    uuid.UUID
	Attempt            int
	ContentFingerprint string
}

// AppendSectionParams carries the next section summary of a run, before validation.
type AppendSectionParams struct {
	RunID              uuid.UUID
	SectionIndex       int
	SourceChunkIndices []int32
	SummaryText        string
	InputTokens        *int32
	OutputTokens       *int32
}

// RunRepository reads and writes summarization runs and their sections, and every statement it issues binds its values as parameters.
type RunRepository struct {
	pool *pgxpool.Pool
}

// NewRunRepository builds a repository over an established connection pool.
func NewRunRepository(pool *pgxpool.Pool) (*RunRepository, error) {
	if pool == nil {
		return nil, errors.New("create summarization run repository: database pool is required")
	}

	return &RunRepository{pool: pool}, nil
}

// CreateOrLoad records the run of a processing job the first time it is called and returns the stored run afterwards, so one job keeps a single run and a retry resumes it instead of starting a second one.
func (r *RunRepository) CreateOrLoad(ctx context.Context, params CreateRunParams) (*Run, error) {
	if err := validateCreateRunParams(params); err != nil {
		return nil, fmt.Errorf("create summarization run: %w", err)
	}

	// The unique job constraint is the one run per job rule, so the loser of a concurrent first create falls through to the load.
	const insertQuery = `INSERT INTO summarization_runs (document_id, processing_job_id, attempt, content_fingerprint)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (processing_job_id) DO NOTHING
		RETURNING ` + runColumns

	run := &Run{}
	err := r.pool.QueryRow(ctx, insertQuery,
		params.DocumentID, params.ProcessingJobID, params.Attempt, params.ContentFingerprint,
	).Scan(runScanTargets(run)...)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("create summarization run for processing job %s: %w", params.ProcessingJobID, err)
		}

		return r.LoadByJob(ctx, params.ProcessingJobID)
	}

	return run, nil
}

// LoadByJob returns the stored run of a processing job, and ErrRunNotFound when the job has none.
func (r *RunRepository) LoadByJob(ctx context.Context, processingJobID uuid.UUID) (*Run, error) {
	if processingJobID == uuid.Nil {
		return nil, errors.New("load summarization run: processing job id is required")
	}

	const query = `SELECT ` + runColumns + ` FROM summarization_runs WHERE processing_job_id = $1`

	run := &Run{}
	if err := r.pool.QueryRow(ctx, query, processingJobID).Scan(runScanTargets(run)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("load summarization run for processing job %s: %w", processingJobID, ErrRunNotFound)
		}

		return nil, fmt.Errorf("load summarization run for processing job %s: %w", processingJobID, err)
	}

	return run, nil
}

// Restart is the clean-restart path for a fingerprint-mismatched or stale run on the same processing job, where the unique constraint on processing_job_id keeps one run per job so prior run history is intentionally not retained across a restart and the attempt-level history lives on processing_jobs.attempts; exactly one attempt per job inserts this row at a time, so a concurrent insert on the same processing_job_id cannot occur in the worker flow.
func (r *RunRepository) Restart(ctx context.Context, params CreateRunParams) (*Run, error) {
	if err := validateCreateRunParams(params); err != nil {
		return nil, fmt.Errorf("restart summarization run: %w", err)
	}

	// The insert is unguarded because the delete of the same transaction removed the row the unique job constraint would conflict with.
	const insertQuery = `INSERT INTO summarization_runs (document_id, processing_job_id, attempt, content_fingerprint)
		VALUES ($1, $2, $3, $4)
		RETURNING ` + runColumns

	run := &Run{}
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`DELETE FROM section_summaries WHERE summarization_run_id =
				(SELECT id FROM summarization_runs WHERE processing_job_id = $1)`,
			params.ProcessingJobID,
		); err != nil {
			return fmt.Errorf("discard the sections of the summarization run of processing job %s: %w", params.ProcessingJobID, err)
		}

		if _, err := tx.Exec(ctx,
			`DELETE FROM summarization_runs WHERE processing_job_id = $1`, params.ProcessingJobID,
		); err != nil {
			return fmt.Errorf("discard the summarization run of processing job %s: %w", params.ProcessingJobID, err)
		}

		if err := tx.QueryRow(ctx, insertQuery,
			params.DocumentID, params.ProcessingJobID, params.Attempt, params.ContentFingerprint,
		).Scan(runScanTargets(run)...); err != nil {
			return fmt.Errorf("record the fresh summarization run of processing job %s: %w", params.ProcessingJobID, err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return run, nil
}

// AppendSection stores the next section summary of a running run, rejecting an index that is not the run's next contiguous one so the stored sections always form an ordered prefix a retry can resume from.
func (r *RunRepository) AppendSection(ctx context.Context, params AppendSectionParams) (*SectionSummary, error) {
	if err := validateAppendSectionParams(params); err != nil {
		return nil, fmt.Errorf("append section %d: %w", params.SectionIndex, err)
	}

	const insertQuery = `INSERT INTO section_summaries (
			summarization_run_id, section_index, source_chunk_indices, summary_text, input_tokens, output_tokens
		)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING ` + sectionColumns

	section := &SectionSummary{}
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		// The run row is locked first, so two concurrent appends to one run are serialized onto the same next index.
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM summarization_runs WHERE id = $1 FOR UPDATE`, params.RunID).Scan(&status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("append section %d: %w", params.SectionIndex, ErrRunNotFound)
			}

			return fmt.Errorf("read summarization run %s: %w", params.RunID, err)
		}
		if status != statusRunning {
			return fmt.Errorf("append section %d to summarization run %s: %w", params.SectionIndex, params.RunID, ErrRunNotRunning)
		}

		// The next index is the highest stored one plus one, which rejects both a repeat of a stored index and a gap.
		var nextIndex int
		if err := tx.QueryRow(ctx,
			`SELECT COALESCE(max(section_index), 0) + 1 FROM section_summaries WHERE summarization_run_id = $1`,
			params.RunID,
		).Scan(&nextIndex); err != nil {
			return fmt.Errorf("read the sections of summarization run %s: %w", params.RunID, err)
		}
		if params.SectionIndex != nextIndex {
			return fmt.Errorf("append section %d to summarization run %s: %w", params.SectionIndex, params.RunID, ErrSectionOutOfOrder)
		}

		if err := tx.QueryRow(ctx, insertQuery,
			params.RunID, params.SectionIndex, params.SourceChunkIndices, params.SummaryText,
			params.InputTokens, params.OutputTokens,
		).Scan(sectionScanTargets(section)...); err != nil {
			return fmt.Errorf("append section %d to summarization run %s: %w", params.SectionIndex, params.RunID, err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return section, nil
}

// Sections returns the section summaries of a run ordered by section_index, and ErrRunNotFound when the run is unknown.
func (r *RunRepository) Sections(ctx context.Context, runID uuid.UUID) ([]SectionSummary, error) {
	if runID == uuid.Nil {
		return nil, errors.New("load sections: run id is required")
	}

	// The run is confirmed first, so an unknown id is never reported as a run that simply holds no sections yet.
	const runQuery = `SELECT 1 FROM summarization_runs WHERE id = $1`
	var exists int
	if err := r.pool.QueryRow(ctx, runQuery, runID).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("load sections of summarization run %s: %w", runID, ErrRunNotFound)
		}

		return nil, fmt.Errorf("load sections of summarization run %s: %w", runID, err)
	}

	const query = `SELECT ` + sectionColumns + `
		FROM section_summaries WHERE summarization_run_id = $1 ORDER BY section_index`

	rows, err := r.pool.Query(ctx, query, runID)
	if err != nil {
		return nil, fmt.Errorf("load sections of summarization run %s: %w", runID, err)
	}
	defer rows.Close()

	sections := make([]SectionSummary, 0)
	for rows.Next() {
		section := SectionSummary{}
		if err := rows.Scan(sectionScanTargets(&section)...); err != nil {
			return nil, fmt.Errorf("scan section of summarization run %s: %w", runID, err)
		}
		sections = append(sections, section)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sections of summarization run %s: %w", runID, err)
	}

	return sections, nil
}

// Complete marks a running run completed, recording when it finished; a run that already settled is rejected.
func (r *RunRepository) Complete(ctx context.Context, runID uuid.UUID) error {
	// The guard answers before the transaction opens, so a rejected call never reaches a nil or unreachable pool.
	if err := validateRunID("complete", runID); err != nil {
		return err
	}

	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return r.CompleteInTx(ctx, tx, runID)
	})
}

// CompleteInTx marks a running run completed inside the caller's transaction, so a worker that completes a document settles its run in the same transaction.
func (r *RunRepository) CompleteInTx(ctx context.Context, tx pgx.Tx, runID uuid.UUID) error {
	if err := validateRunID("complete", runID); err != nil {
		return err
	}

	// Spec 4.8 reserves completed_at for a successful completion, so only this transition sets it.
	const query = `UPDATE summarization_runs
	   SET status = 'completed', completed_at = now(), error_message = NULL, updated_at = now()
	 WHERE id = $1 AND status = 'running'`

	return r.settleRunInTx(ctx, tx, "complete", runID, query, runID)
}

// Fail marks a running run failed, recording the cause while completed_at stays NULL because spec 4.8 reserves that column for a successful completion.
func (r *RunRepository) Fail(ctx context.Context, runID uuid.UUID, cause error) error {
	if err := validateRunID("fail", runID); err != nil {
		return err
	}

	const query = `UPDATE summarization_runs
	   SET status = 'failed', error_message = $2, updated_at = now()
	 WHERE id = $1 AND status = 'running'`

	return r.settleRun(ctx, "fail", runID, query, runID, recordedError(cause))
}

// settleRun applies a guarded transition on its own connection and reports why it reached no row: an unknown run, or one that already settled.
func (r *RunRepository) settleRun(ctx context.Context, action string, runID uuid.UUID, query string, args ...any) error {
	return pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return r.settleRunInTx(ctx, tx, action, runID, query, args...)
	})
}

// settleRunInTx applies a guarded transition inside the caller's transaction and reports why it reached no row: an unknown run, or one that already settled.
func (r *RunRepository) settleRunInTx(ctx context.Context, tx pgx.Tx, action string, runID uuid.UUID, query string, args ...any) error {
	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s summarization run %s: %w", action, runID, err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}

	if _, err := r.runStatus(ctx, runID); err != nil {
		if errors.Is(err, ErrRunNotFound) {
			return fmt.Errorf("%s summarization run %s: %w", action, runID, ErrRunNotFound)
		}

		return fmt.Errorf("%s summarization run %s: %w", action, runID, err)
	}

	return fmt.Errorf("%s summarization run %s: %w", action, runID, ErrRunNotRunning)
}

// runStatus reads the status of a stored run, reporting ErrRunNotFound when the run is unknown.
func (r *RunRepository) runStatus(ctx context.Context, runID uuid.UUID) (string, error) {
	const query = `SELECT status FROM summarization_runs WHERE id = $1`

	var status string
	if err := r.pool.QueryRow(ctx, query, runID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("read summarization run %s: %w", runID, ErrRunNotFound)
		}

		return "", fmt.Errorf("read summarization run %s: %w", runID, err)
	}

	return status, nil
}

// runScanTargets lists the row columns of a run in the order every run statement selects them.
func runScanTargets(run *Run) []any {
	return []any{
		&run.ID, &run.DocumentID, &run.ProcessingJobID, &run.Attempt, &run.Status, &run.ContentFingerprint,
		&run.StartedAt, &run.CompletedAt, &run.ErrorMessage, &run.CreatedAt, &run.UpdatedAt,
	}
}

// sectionScanTargets lists the row columns of a section in the order every section statement selects them.
func sectionScanTargets(section *SectionSummary) []any {
	return []any{
		&section.ID, &section.RunID, &section.SectionIndex, &section.SourceChunkIndices, &section.SummaryText,
		&section.InputTokens, &section.OutputTokens, &section.CreatedAt,
	}
}

// validateRunID refuses the run identifier a settle needs, so a bad call fails before any statement runs.
func validateRunID(action string, runID uuid.UUID) error {
	if runID == uuid.Nil {
		return fmt.Errorf("%s summarization run: run id is required", action)
	}

	return nil
}

// validateCreateRunParams rejects the values the summarization_runs columns cannot hold, so a bad run fails before any statement runs.
func validateCreateRunParams(params CreateRunParams) error {
	switch {
	case params.DocumentID == uuid.Nil:
		return errors.New("document id is required")
	case params.ProcessingJobID == uuid.Nil:
		return errors.New("processing job id is required")
	case params.Attempt < 1:
		return fmt.Errorf("attempt %d is outside the column range", params.Attempt)
	case strings.TrimSpace(params.ContentFingerprint) == "":
		return errors.New("content fingerprint is required")
	}

	return nil
}

// validateAppendSectionParams rejects the values the section_summaries columns cannot hold, so a bad section fails before the transaction opens.
func validateAppendSectionParams(params AppendSectionParams) error {
	switch {
	case params.RunID == uuid.Nil:
		return errors.New("run id is required")
	case params.SectionIndex < 1:
		return fmt.Errorf("section index %d is outside the column range", params.SectionIndex)
	// A nil slice would bind as NULL, which the NOT NULL array column rejects, while an empty array is a value the column holds.
	case params.SourceChunkIndices == nil:
		return errors.New("source chunk indices are required")
	case strings.TrimSpace(params.SummaryText) == "":
		return errors.New("summary text is required")
	}
	for _, index := range params.SourceChunkIndices {
		// An index below the chunk_index boundary would fail only inside the array column, after the run row was already locked.
		if index < 1 {
			return fmt.Errorf("source chunk index %d is outside the column range", index)
		}
	}
	if err := validateTokenCount("input_tokens", params.InputTokens); err != nil {
		return err
	}
	if err := validateTokenCount("output_tokens", params.OutputTokens); err != nil {
		return err
	}

	return nil
}

// recordedError maps a cause onto the value the run row stores, staying NULL when no cause was given, because an empty string would read as a recorded failure.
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
