package summarizer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarization"
)

var (
	ErrEmptyContent = errors.New("extracted content is empty")

	ErrContentChanged = errors.New("extracted content changed since the run was recorded")

	ErrStaleSections = errors.New("stored sections do not back this attempt")

	ErrInvalidOutput = errors.New("provider output is not a valid structured summary")
)

const statusRunning = "running"

var _ RunStore = (*summaries.RunRepository)(nil)

type Request struct {
	DocumentID      uuid.UUID
	ProcessingJobID uuid.UUID

	Attempt int

	Chunks []Chunk
}

type Result struct {
	RunID uuid.UUID

	Summary summaries.StructuredSummary
	Model   string

	InputTokens  *int32
	OutputTokens *int32
	TotalTokens  *int32

	DurationMs int64

	Sections       int
	ReusedSections int
}

type RunStore interface {
	CreateOrLoad(ctx context.Context, params summaries.CreateRunParams) (*summaries.Run, error)
	Sections(ctx context.Context, runID uuid.UUID) ([]summaries.SectionSummary, error)
	AppendSection(ctx context.Context, params summaries.AppendSectionParams) (*summaries.SectionSummary, error)
	Fail(ctx context.Context, runID uuid.UUID, cause error) error
	Restart(ctx context.Context, params summaries.CreateRunParams) (*summaries.Run, error)
}

type Engine struct {
	provider    summarization.Provider
	runs        RunStore
	limits      budget
	maxSections int
}

// NewEngine builds the engine over the provider it calls and the run store it resumes through.
func NewEngine(provider summarization.Provider, runs RunStore, config Config) (*Engine, error) {
	switch {
	case provider == nil:
		return nil, errors.New("create summarization engine: provider is required")
	case runs == nil:
		return nil, errors.New("create summarization engine: run store is required")
	}

	limits, err := resolveBudget(config)
	if err != nil {
		return nil, fmt.Errorf("create summarization engine: %w", err)
	}

	maxSections := config.MaxSections
	if maxSections == 0 {
		maxSections = DefaultMaxSections
	}
	if maxSections < 1 {
		return nil, fmt.Errorf("create summarization engine: maximum sections %d must be positive", config.MaxSections)
	}

	return &Engine{provider: provider, runs: runs, limits: limits, maxSections: maxSections}, nil
}

// Summarize produces the structured summary of one document. Content that fits the input budget is summarized in one provider call; anything larger is summarized section by section, each stored before the next begins. The run is left running so the caller completes it with the summary it saves, and no failure path persists a summary.
func (e *Engine) Summarize(ctx context.Context, request Request) (Result, error) {
	started := time.Now()
	chunks := orderedChunks(request.Chunks)
	if !hasContent(chunks) {
		return Result{}, fmt.Errorf("summarize document %s: %w", request.DocumentID, ErrEmptyContent)
	}

	fingerprint := ContentFingerprint(chunks)
	run, err := e.run(ctx, request, fingerprint)
	if err != nil {
		return Result{}, err
	}

	sections, err := splitSections(chunks, e.limits.sectionInputTokens, e.limits.charactersPerToken, e.maxSections)
	if err != nil {
		return Result{}, fmt.Errorf("summarize document %s: %w", request.DocumentID, err)
	}

	if err := sectionOverBudget(sections, e.limits); err != nil {
		return Result{}, fmt.Errorf("summarize document %s: %w", request.DocumentID, err)
	}

	if len(sections) == 1 {
		return e.summarizeWhole(ctx, run, request, sections[0], started)
	}

	params := summaries.CreateRunParams{
		DocumentID:         request.DocumentID,
		ProcessingJobID:    request.ProcessingJobID,
		Attempt:            request.Attempt,
		ContentFingerprint: fingerprint,
	}
	reusable, run, err := e.reusableSections(ctx, run, sections, params)
	if err != nil {
		return Result{}, err
	}

	notes := make([]string, 0, len(sections))
	notes = append(notes, reusable...)
	usage := tokenUsage{}
	for position, planned := range sections {
		if position < len(reusable) {
			continue
		}

		note, err := e.summarizeSection(ctx, run, request, position+1, len(sections), planned)
		if err != nil {
			return Result{}, err
		}
		notes = append(notes, note.text)
		usage.add(note.result)
	}

	combined, err := e.call(ctx, run, request.DocumentID, "combine the sections", summarization.Request{
		SystemPrompt:    combineSystemPrompt,
		UserPrompt:      combineUserPrompt(notes),
		MaxInputTokens:  e.limits.maxInputTokens,
		MaxOutputTokens: e.limits.combineOutputTokens,
	})
	if err != nil {
		return Result{}, err
	}
	usage.add(combined)

	summary, err := decodeSummary(combined.Text)
	if err != nil {
		return Result{}, fmt.Errorf("combine the sections of document %s: %w", request.DocumentID, err)
	}

	return Result{
		RunID:          run.ID,
		Summary:        summary,
		Model:          combined.Model,
		InputTokens:    usage.input,
		OutputTokens:   usage.output,
		TotalTokens:    usage.total,
		DurationMs:     time.Since(started).Milliseconds(),
		Sections:       len(sections),
		ReusedSections: len(reusable),
	}, nil
}

func (e *Engine) summarizeWhole(ctx context.Context, run *summaries.Run, request Request, planned section, started time.Time) (Result, error) {
	combined, err := e.call(ctx, run, request.DocumentID, "summarize the document", summarization.Request{
		SystemPrompt:    documentSystemPrompt,
		UserPrompt:      documentUserPrompt(planned.text()),
		MaxInputTokens:  e.limits.maxInputTokens,
		MaxOutputTokens: e.limits.combineOutputTokens,
	})
	if err != nil {
		return Result{}, err
	}

	summary, err := decodeSummary(combined.Text)
	if err != nil {
		return Result{}, fmt.Errorf("summarize the document %s: %w", request.DocumentID, err)
	}

	usage := tokenUsage{}
	usage.add(combined)

	return Result{
		RunID:          run.ID,
		Summary:        summary,
		Model:          combined.Model,
		InputTokens:    usage.input,
		OutputTokens:   usage.output,
		TotalTokens:    usage.total,
		DurationMs:     time.Since(started).Milliseconds(),
		Sections:       1,
		ReusedSections: 0,
	}, nil
}

func (e *Engine) summarizeSection(
	ctx context.Context,
	run *summaries.Run,
	request Request,
	number, total int,
	planned section,
) (sectionNote, error) {
	label := fmt.Sprintf("summarize section %d of %d", number, total)
	result, err := e.call(ctx, run, request.DocumentID, label, summarization.Request{
		SystemPrompt:    sectionSystemPrompt,
		UserPrompt:      sectionUserPrompt(number, total, planned.text()),
		MaxInputTokens:  e.limits.maxInputTokens,
		MaxOutputTokens: e.limits.sectionOutputTokens,
	})
	if err != nil {
		return sectionNote{}, err
	}

	if _, err := e.runs.AppendSection(ctx, summaries.AppendSectionParams{
		RunID:              run.ID,
		SectionIndex:       number,
		SourceChunkIndices: planned.chunkIndices(),
		SummaryText:        result.Text,
		InputTokens:        result.InputTokens,
		OutputTokens:       result.OutputTokens,
	}); err != nil {
		return sectionNote{}, fmt.Errorf("store section %d of document %s: %w", number, request.DocumentID, err)
	}

	return sectionNote{text: result.Text, result: result}, nil
}

type sectionNote struct {
	text   string
	result summarization.Result
}

func (e *Engine) call(
	ctx context.Context,
	run *summaries.Run,
	documentID uuid.UUID,
	label string,
	request summarization.Request,
) (summarization.Result, error) {
	result, err := e.provider.Summarize(ctx, request)
	if err == nil {
		return result, nil
	}

	if summarization.IsPermanent(err) {
		if failErr := e.failRun(ctx, run.ID, err); failErr != nil {
			return summarization.Result{}, fmt.Errorf("%s of document %s: %w: %w", label, documentID, err, failErr)
		}
	}

	return summarization.Result{}, fmt.Errorf("%s of document %s: %w", label, documentID, err)
}

func (e *Engine) run(ctx context.Context, request Request, fingerprint string) (*summaries.Run, error) {
	params := summaries.CreateRunParams{
		DocumentID:         request.DocumentID,
		ProcessingJobID:    request.ProcessingJobID,
		Attempt:            request.Attempt,
		ContentFingerprint: fingerprint,
	}

	run, err := e.runs.CreateOrLoad(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("load the summarization run of processing job %s: %w", request.ProcessingJobID, err)
	}

	if run.Status != statusRunning {
		return e.restart(ctx, run, params,
			fmt.Errorf("summarization run %s is %s: %w", run.ID, run.Status, ErrStaleSections))
	}
	if run.ContentFingerprint != fingerprint {
		return e.restart(ctx, run, params,
			fmt.Errorf("summarization run %s recorded fingerprint %s: %w", run.ID, run.ContentFingerprint, ErrContentChanged))
	}

	return run, nil
}

func (e *Engine) reusableSections(
	ctx context.Context,
	run *summaries.Run,
	planned []section,
	params summaries.CreateRunParams,
) ([]string, *summaries.Run, error) {
	stored, err := e.runs.Sections(ctx, run.ID)
	if err != nil {
		return nil, run, fmt.Errorf("load the stored sections of summarization run %s: %w", run.ID, err)
	}

	notes, reusable := reusableNotes(planned, stored)
	if reusable {
		return notes, run, nil
	}

	fresh, err := e.restart(ctx, run, params,
		fmt.Errorf("summarization run %s holds %d sections that do not back this attempt: %w", run.ID, len(stored), ErrStaleSections))
	if err != nil {
		return nil, run, err
	}

	return nil, fresh, nil
}

func reusableNotes(planned []section, stored []summaries.SectionSummary) ([]string, bool) {
	if len(stored) > len(planned) {
		return nil, false
	}

	notes := make([]string, 0, len(stored))
	for position, section := range stored {
		if section.SectionIndex != position+1 || !sameChunkIndices(planned[position], section.SourceChunkIndices) {
			return nil, false
		}
		notes = append(notes, section.SummaryText)
	}

	return notes, true
}

func (e *Engine) restart(
	ctx context.Context,
	run *summaries.Run,
	params summaries.CreateRunParams,
	cause error,
) (*summaries.Run, error) {
	if err := e.runs.Fail(ctx, run.ID, cause); err != nil && !errors.Is(err, summaries.ErrRunNotRunning) {
		return nil, fmt.Errorf("discard summarization run %s: %w", run.ID, err)
	}

	fresh, err := e.runs.Restart(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("restart summarization for processing job %s: %w", params.ProcessingJobID, err)
	}

	return fresh, nil
}

func (e *Engine) failRun(ctx context.Context, runID uuid.UUID, cause error) error {
	if err := e.runs.Fail(ctx, runID, cause); err != nil && !errors.Is(err, summaries.ErrRunNotRunning) {
		return fmt.Errorf("fail summarization run %s: %w", runID, err)
	}

	return nil
}

func decodeSummary(text string) (summaries.StructuredSummary, error) {
	var summary summaries.StructuredSummary
	if err := json.Unmarshal([]byte(text), &summary); err != nil {
		return summaries.StructuredSummary{}, fmt.Errorf("decode the provider answer: %v: %w", err, ErrInvalidOutput)
	}

	normalized, err := summary.Normalize()
	if err != nil {
		return summaries.StructuredSummary{}, fmt.Errorf("validate the provider answer: %v: %w", err, ErrInvalidOutput)
	}

	return normalized, nil
}

type tokenUsage struct {
	input  *int32
	output *int32
	total  *int32
}

func (u *tokenUsage) add(result summarization.Result) {
	u.input = addCount(u.input, result.InputTokens)
	u.output = addCount(u.output, result.OutputTokens)
	u.total = addCount(u.total, result.TotalTokens)
}

func addCount(aggregate, reported *int32) *int32 {
	if reported == nil {
		return aggregate
	}
	if aggregate == nil {
		sum := *reported

		return &sum
	}
	*aggregate += *reported

	return aggregate
}
