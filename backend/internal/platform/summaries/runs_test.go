package summaries

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestValidateCreateRunParamsRejectsInvalidRuns(t *testing.T) {
	valid := validCreateRunParams()
	cases := []struct {
		name   string
		mutate func(*CreateRunParams)
	}{
		{name: "no document", mutate: func(p *CreateRunParams) { p.DocumentID = uuid.Nil }},
		{name: "no processing job", mutate: func(p *CreateRunParams) { p.ProcessingJobID = uuid.Nil }},
		{name: "zero attempt", mutate: func(p *CreateRunParams) { p.Attempt = 0 }},
		{name: "negative attempt", mutate: func(p *CreateRunParams) { p.Attempt = -1 }},
		{name: "blank fingerprint", mutate: func(p *CreateRunParams) { p.ContentFingerprint = "  " }},
		{name: "empty fingerprint", mutate: func(p *CreateRunParams) { p.ContentFingerprint = "" }},
	}
	for _, testCase := range cases {
		params := valid
		testCase.mutate(&params)
		if err := validateCreateRunParams(params); err == nil {
			t.Errorf("validateCreateRunParams() with %s error = nil, want a rejection", testCase.name)
		}
	}
}

func TestValidateCreateRunParamsAcceptsAValidRun(t *testing.T) {
	if err := validateCreateRunParams(validCreateRunParams()); err != nil {
		t.Errorf("validateCreateRunParams() error = %v, want a valid run accepted", err)
	}
}

func TestValidateAppendSectionParamsRejectsInvalidSections(t *testing.T) {
	valid := validAppendSectionParams()
	cases := []struct {
		name   string
		mutate func(*AppendSectionParams)
	}{
		{name: "no run", mutate: func(p *AppendSectionParams) { p.RunID = uuid.Nil }},
		{name: "zero section index", mutate: func(p *AppendSectionParams) { p.SectionIndex = 0 }},
		{name: "negative section index", mutate: func(p *AppendSectionParams) { p.SectionIndex = -2 }},
		{name: "nil chunk indices", mutate: func(p *AppendSectionParams) { p.SourceChunkIndices = nil }},
		{name: "zero chunk index", mutate: func(p *AppendSectionParams) { p.SourceChunkIndices = []int32{0} }},
		{name: "negative chunk index", mutate: func(p *AppendSectionParams) { p.SourceChunkIndices = []int32{1, -3} }},
		{name: "blank summary text", mutate: func(p *AppendSectionParams) { p.SummaryText = " \t " }},
		{name: "empty summary text", mutate: func(p *AppendSectionParams) { p.SummaryText = "" }},
		{name: "negative input tokens", mutate: func(p *AppendSectionParams) { p.InputTokens = int32Pointer(-1) }},
		{name: "negative output tokens", mutate: func(p *AppendSectionParams) { p.OutputTokens = int32Pointer(-5) }},
	}
	for _, testCase := range cases {
		params := valid
		testCase.mutate(&params)
		if err := validateAppendSectionParams(params); err == nil {
			t.Errorf("validateAppendSectionParams() with %s error = nil, want a rejection", testCase.name)
		}
	}
}

func TestValidateAppendSectionParamsAcceptsUnknownTokenCountsAndAnEmptyIndexList(t *testing.T) {
	params := validAppendSectionParams()
	params.InputTokens = nil
	params.OutputTokens = nil
	params.SourceChunkIndices = []int32{}

	if err := validateAppendSectionParams(params); err != nil {
		t.Errorf("validateAppendSectionParams() error = %v, want unknown tokens and an empty index list accepted", err)
	}
}

func TestNewRunRepositoryRejectsAMissingPool(t *testing.T) {
	if _, err := NewRunRepository(nil); err == nil {
		t.Error("NewRunRepository() error = nil, want a rejection")
	}
}

func TestRunRepositoryGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	// The empty pool field proves the guards and validation answer before any statement is issued.
	repository := &RunRepository{}

	if _, err := repository.CreateOrLoad(context.Background(), CreateRunParams{}); err == nil || errors.Is(err, ErrRunNotFound) {
		t.Errorf("CreateOrLoad() without identifiers error = %v, want a validation rejection before any query", err)
	}
	if _, err := repository.LoadByJob(context.Background(), uuid.Nil); err == nil || errors.Is(err, ErrRunNotFound) {
		t.Errorf("LoadByJob() without a job id error = %v, want a validation rejection before any query", err)
	}
	if _, err := repository.AppendSection(context.Background(), AppendSectionParams{}); err == nil || errors.Is(err, ErrRunNotFound) ||
		errors.Is(err, ErrSectionOutOfOrder) {
		t.Errorf("AppendSection() without identifiers error = %v, want a validation rejection before any query", err)
	}

	invalid := validAppendSectionParams()
	invalid.SummaryText = " "
	if _, err := repository.AppendSection(context.Background(), invalid); err == nil ||
		errors.Is(err, ErrRunNotFound) || errors.Is(err, ErrSectionOutOfOrder) {
		t.Errorf("AppendSection() with a blank summary error = %v, want a validation rejection before any query", err)
	}

	if _, err := repository.Sections(context.Background(), uuid.Nil); err == nil || errors.Is(err, ErrRunNotFound) {
		t.Errorf("Sections() without a run id error = %v, want a validation rejection before any query", err)
	}

	if err := repository.Complete(context.Background(), uuid.Nil); err == nil || errors.Is(err, ErrRunNotFound) ||
		errors.Is(err, ErrRunNotRunning) {
		t.Errorf("Complete() without a run id error = %v, want a validation rejection before any query", err)
	}
	if err := repository.Fail(context.Background(), uuid.Nil, errors.New("cause")); err == nil || errors.Is(err, ErrRunNotFound) ||
		errors.Is(err, ErrRunNotRunning) {
		t.Errorf("Fail() without a run id error = %v, want a validation rejection before any query", err)
	}
}

func TestRecordedErrorStaysNullWhenNoCauseWasGiven(t *testing.T) {
	if cause := recordedError(nil); cause != nil {
		t.Errorf("recordedError(nil) = %v, want NULL", cause)
	}
	if cause := recordedError(errors.New("   ")); cause != nil {
		t.Errorf("recordedError(blank) = %v, want NULL", cause)
	}
	if cause := recordedError(errors.New(strings.Repeat("a", 8))); cause != "aaaaaaaa" {
		t.Errorf("recordedError(cause) = %v, want the trimmed message", cause)
	}
}

// validCreateRunParams returns the run parameters one first attempt records.
func validCreateRunParams() CreateRunParams {
	return CreateRunParams{
		DocumentID:         uuid.New(),
		ProcessingJobID:    uuid.New(),
		Attempt:            1,
		ContentFingerprint: strings.Repeat("a", 64),
	}
}

// validAppendSectionParams returns the first section of a run, which no token counts were reported for.
func validAppendSectionParams() AppendSectionParams {
	return AppendSectionParams{
		RunID:              uuid.New(),
		SectionIndex:       1,
		SourceChunkIndices: []int32{1, 2},
		SummaryText:        "section overview",
	}
}
