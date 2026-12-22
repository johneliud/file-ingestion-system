package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/contents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/extraction"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarization"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarizer"
)

var (
	testDocumentID = uuid.MustParse("22222222-2222-2222-2222-222222222222")
	testUserID     = uuid.MustParse("33333333-3333-3333-3333-333333333333")
	testJobID      = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	testLeaseToken = uuid.MustParse("44444444-4444-4444-4444-444444444444")
	testRunID      = uuid.MustParse("55555555-5555-5555-5555-555555555555")
)

const (
	testMaxBytes int64 = 32

	testMaxPages = 100

	testExtractionTimeout = 30 * time.Second
	testRenewalInterval   = 5 * time.Millisecond

	testStoredDocument      = "%PDF-1.7 stored document"
	testExtractedFirstPage  = "page one alpha"
	testExtractedSecondPage = ""
)

func claimedJob() *jobs.Job {
	return &jobs.Job{
		ID:             testJobID,
		DocumentID:     testDocumentID,
		UserID:         testUserID,
		StorageKey:     "users/" + testUserID.String() + "/" + testDocumentID.String(),
		FileExtension:  ".pdf",
		Attempt:        1,
		LeaseToken:     testLeaseToken,
		LeaseExpiresAt: time.Now().Add(2 * time.Minute),
	}
}

func twoPageResult() extraction.Result {
	return extraction.Result{Chunks: []extraction.Chunk{
		{Index: 1, PageNumber: new(1), Text: testExtractedFirstPage, CharacterCount: len(testExtractedFirstPage)},
		{Index: 2, PageNumber: new(2), Text: testExtractedSecondPage, CharacterCount: 0},
	}}
}

type fixture struct {
	jobs          *fakeJobQueue
	documents     *fakeDocumentRepository
	contents      *fakeContentRepository
	store         *fakeObjectStore
	engine        *fakeEngine
	summarization *fakeSummarization
	logger        *slog.Logger
	pipeline      *pipeline
	order         *callOrder
}

type fakeSummarization struct {
	engine      *fakeSummarizationEngine
	runs        *fakeRunStore
	completions *fakeCompletionStore
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	order := &callOrder{}
	f := &fixture{
		jobs:      &fakeJobQueue{renewApplied: true},
		documents: &fakeDocumentRepository{markExtractingApplied: true, completeExtractionApplied: true, order: order},
		contents:  &fakeContentRepository{result: extractedContent()},
		store:     &fakeObjectStore{content: []byte(testStoredDocument), order: order},
		engine:    &fakeEngine{result: twoPageResult()},
		summarization: &fakeSummarization{
			engine:      &fakeSummarizationEngine{result: summarizedDocument()},
			runs:        &fakeRunStore{run: storedRun()},
			completions: &fakeCompletionStore{applied: true},
		},
		order: order,
	}

	logger, err := platformlogger.New(config.LogConfig{Level: "INFO", Format: "text"}, io.Discard)
	if err != nil {
		t.Fatalf("logger.New() error = %v", err)
	}
	f.logger = logger

	extractionPipeline, err := newPipeline(logger, f.jobs, f.documents, f.contents, f.store, f.engine,
		summarizationStage{
			engine:      f.summarization.engine,
			runs:        f.summarization.runs,
			completions: f.summarization.completions,
		},
		extraction.Limits{MaxBytes: testMaxBytes, MaxPages: testMaxPages}, testExtractionTimeout, testRenewalInterval)
	if err != nil {
		t.Fatalf("newPipeline() error = %v", err)
	}
	f.pipeline = extractionPipeline

	return f
}

func (f *fixture) run(ctx context.Context) {
	f.pipeline.run(ctx, claimedJob())
}

func extractedContent() *contents.Result {
	firstPage := pageNumber(1)
	secondPage := pageNumber(2)

	return &contents.Result{
		DocumentID: testDocumentID,
		Extractor:  "pdf",
		PageCount:  2,
		ChunkCount: 2,
		Chunks: []contents.Chunk{
			{Index: 1, PageNumber: firstPage, Text: testExtractedFirstPage, CharacterCount: len(testExtractedFirstPage)},
			{Index: 2, PageNumber: secondPage, Text: testExtractedSecondPage},
		},
	}
}

func storedRun() *summaries.Run {
	return &summaries.Run{
		ID:                 testRunID,
		DocumentID:         testDocumentID,
		ProcessingJobID:    testJobID,
		Attempt:            1,
		Status:             "running",
		ContentFingerprint: "fingerprint",
	}
}

func summarizedDocument() summarizer.Result {
	inputTokens := int32(120)
	outputTokens := int32(48)
	totalTokens := int32(168)

	return summarizer.Result{
		RunID:        testRunID,
		Model:        "provider-model",
		InputTokens:  &inputTokens,
		OutputTokens: &outputTokens,
		TotalTokens:  &totalTokens,
		DurationMs:   17,
		Sections:     1,
		Summary: summaries.StructuredSummary{
			Overview:          "overview",
			KeyPoints:         []string{"point"},
			ImportantFindings: []string{"finding"},
			Conclusions:       []string{"conclusion"},
			NotableDetails:    []string{"detail"},
		},
	}
}

func pageNumber(page int) *int {
	return new(page)
}

func TestRunStoresTheExtractedResultAndCompletesTheJob(t *testing.T) {
	f := newFixture(t)
	f.engine.delay = 3 * testRenewalInterval
	f.run(context.Background())

	saves := f.contents.saved()
	if len(saves) != 1 {
		t.Fatalf("Save() calls = %d, want exactly one", len(saves))
	}
	save := saves[0]
	if save.userID != testUserID || save.documentID != testDocumentID {
		t.Errorf("Save() scope = (%s, %s), want the owner and document of the job", save.userID, save.documentID)
	}
	if save.params.Extractor != "pdf" {
		t.Errorf("Save() extractor = %q, want pdf", save.params.Extractor)
	}
	want := []contents.ExtractedChunk{
		{PageNumber: pageNumber(1), Text: testExtractedFirstPage},
		{PageNumber: pageNumber(2), Text: testExtractedSecondPage},
	}
	if len(save.params.Chunks) != len(want) {
		t.Fatalf("Save() chunks = %d, want %d", len(save.params.Chunks), len(want))
	}
	for position, wantChunk := range want {
		got := save.params.Chunks[position]
		if got.Text != wantChunk.Text {
			t.Errorf("Save() chunk %d text = %q, want %q", position+1, got.Text, wantChunk.Text)
		}
		switch {
		case wantChunk.PageNumber == nil && got.PageNumber != nil:
			t.Errorf("Save() chunk %d page number = %d, want none", position+1, *got.PageNumber)
		case wantChunk.PageNumber != nil && got.PageNumber == nil:
			t.Errorf("Save() chunk %d page number = none, want %d", position+1, *wantChunk.PageNumber)
		case wantChunk.PageNumber != nil && *got.PageNumber != *wantChunk.PageNumber:
			t.Errorf("Save() chunk %d page number = %d, want %d", position+1, *got.PageNumber, *wantChunk.PageNumber)
		}
	}

	completions := f.summarization.completions.recordedCompletions()
	if len(completions) != 1 {
		t.Fatalf("Complete() calls = %d, want one under the lease the claim assigned", len(completions))
	}
	completion := completions[0]
	if completion.job.LeaseToken != testLeaseToken {
		t.Errorf("Complete() lease token = %s, want the one the claim assigned", completion.job.LeaseToken)
	}
	if completion.provider != summarization.ProviderName {
		t.Errorf("Complete() provider = %q, want %q", completion.provider, summarization.ProviderName)
	}
	if completion.result.RunID != testRunID || completion.result.Model != "provider-model" {
		t.Errorf("Complete() result = (%s, %s), want the run and model the engine reported", completion.result.RunID, completion.result.Model)
	}
	if f.jobs.recordedFailures() != nil {
		t.Error("Fail() was called, want a successful run to settle nothing as failed")
	}
	if summaries := f.summarization.engine.recordedRequests(); len(summaries) != 1 {
		t.Fatalf("Summarize() calls = %d, want one summarization attempt", len(summaries))
	}
	if keys := f.store.requestedKeys(); len(keys) != 1 || keys[0] != claimedJob().StorageKey {
		t.Errorf("Get() keys = %v, want the storage key of the claimed job", keys)
	}
	if extensions := f.engine.recordedExtensions(); len(extensions) != 1 || extensions[0] != ".pdf" {
		t.Errorf("Extract() extensions = %v, want the extension of the claimed job", extensions)
	}
	limits, size := f.engine.recordedLimits()
	if limits.MaxBytes != testMaxBytes || limits.MaxPages != testMaxPages {
		t.Errorf("Extract() limits = (%d, %d), want (%d, %d)",
			limits.MaxBytes, limits.MaxPages, testMaxBytes, testMaxPages)
	}
	if size != int64(len(testStoredDocument)) {
		t.Errorf("Extract() size = %d, want the %d buffered bytes", size, len(testStoredDocument))
	}
	if renewals := f.jobs.renewalCount(); renewals < 1 {
		t.Error("Renew() was never called, want the lease held while the job runs")
	}
	if marks := f.documents.markedExtracting(); len(marks) != 1 {
		t.Errorf("MarkExtracting() calls = %d, want the extraction stage entered once", len(marks))
	}
	extractionCompletions := f.documents.extractionCompletions()
	if len(extractionCompletions) != 1 {
		t.Fatalf("CompleteExtraction() calls = %d, want the summarization stage entered once", len(extractionCompletions))
	}
	if extractionCompletions[0].userID != testUserID || extractionCompletions[0].documentID != testDocumentID || extractionCompletions[0].leaseToken != testLeaseToken {
		t.Errorf("CompleteExtraction() scope = (%s, %s, %s), want the owner, document and lease of the job",
			extractionCompletions[0].userID, extractionCompletions[0].documentID, extractionCompletions[0].leaseToken)
	}
}

func TestRunFailsATextFreeDocumentPermanently(t *testing.T) {
	f := newFixture(t)
	f.engine.result = extraction.Result{}
	f.summarization.runs.run = nil
	f.summarization.engine.err = fmt.Errorf("summarize document %s: %w", testDocumentID, summarizer.ErrEmptyContent)
	f.run(context.Background())

	saves := f.contents.saved()
	if len(saves) != 1 {
		t.Fatalf("Save() calls = %d, want exactly one", len(saves))
	}
	if len(saves[0].params.Chunks) != 0 {
		t.Errorf("Save() chunks = %+v, want none for a text-free document", saves[0].params.Chunks)
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %d, want no summary committed for a text-free document", len(completions))
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 {
		t.Fatalf("Fail() calls = %d, want the empty content reported once", len(failures))
	}
	if !failures[0].permanent {
		t.Error("Fail() was not permanent, want the empty content to fail the job immediately")
	}
	if !errors.Is(failures[0].cause, summarizer.ErrEmptyContent) {
		t.Errorf("Fail() cause = %v, want the empty content reported", failures[0].cause)
	}
	if settled := f.summarization.runs.recordedFailures(); len(settled) != 0 {
		t.Errorf("run Fail() calls = %d, want no run settled for an attempt that recorded none", len(settled))
	}
}

func TestRunRecordsAnExtractionFailureAndLeavesTheResultUnwritten(t *testing.T) {
	f := newFixture(t)
	f.engine.err = extraction.ErrMalformed
	f.run(context.Background())

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want none for a malformed document", len(saves))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %+v, want nothing settled for a malformed document", completions)
	}
	if attempts := f.summarization.engine.recordedRequests(); len(attempts) != 0 {
		t.Errorf("Summarize() calls = %d, want no summarization attempt for a malformed document", len(attempts))
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 {
		t.Fatalf("Fail() calls = %d, want the failure recorded once", len(failures))
	}
	if !errors.Is(failures[0].cause, extraction.ErrMalformed) {
		t.Errorf("Fail() cause = %v, want the malformed document reported", failures[0].cause)
	}
	if failures[0].documentID != testDocumentID || failures[0].leaseToken != testLeaseToken {
		t.Errorf("Fail() lease = (%s, %s), want the ones the claim assigned", failures[0].documentID, failures[0].leaseToken)
	}
}

func TestRunReportsAnUnsupportedFormatAsAJobError(t *testing.T) {
	f := newFixture(t)
	f.engine.err = extraction.ErrUnsupportedFormat
	f.run(context.Background())

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want none for a format no extractor reads", len(saves))
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 || !errors.Is(failures[0].cause, extraction.ErrUnsupportedFormat) {
		t.Errorf("Fail() calls = %+v, want the unsupported format recorded once", failures)
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Error("Complete() was called, want no summary committed for a format no extractor reads")
	}
}

func TestRunRejectsAnOversizeDocumentBeforeItExtracts(t *testing.T) {
	f := newFixture(t)
	f.store.content = bytes.Repeat([]byte{0x25}, int(testMaxBytes)+1024)
	f.run(context.Background())

	if calls := f.engine.calls(); calls != 0 {
		t.Errorf("Extract() calls = %d, want the oversize document refused before extraction", calls)
	}
	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want none for an oversize document", len(saves))
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 || !errors.Is(failures[0].cause, extraction.ErrSizeExceeded) {
		t.Errorf("Fail() calls = %+v, want the size limit reported once", failures)
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Error("Complete() was called, want no summary committed for an oversize document")
	}
}

func TestRunRecordsAStorageFailureAsAJobError(t *testing.T) {
	f := newFixture(t)
	f.store.err = errors.New("the object store refused the read")
	f.run(context.Background())

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want none when the object cannot be read", len(saves))
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 {
		t.Fatalf("Fail() calls = %d, want the storage failure recorded once", len(failures))
	}
	if !strings.Contains(failures[0].cause.Error(), f.store.err.Error()) {
		t.Errorf("Fail() cause = %v, want the storage failure reported", failures[0].cause)
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Error("Complete() was called, want no summary committed when the object cannot be read")
	}
}

func TestRunEntersTheExtractionStageBeforeItReadsTheStoredObject(t *testing.T) {
	f := newFixture(t)
	f.store.err = errors.New("the object store refused the read")
	f.run(context.Background())

	if order := f.order.recorded(); len(order) != 2 || order[0] != callMarkExtracting || order[1] != callGetObject {
		t.Errorf("call order = %v, want (MarkExtracting, Get) so the extraction stage opens before the stored object is read", order)
	}
	if marks := f.documents.markedExtracting(); len(marks) != 1 {
		t.Errorf("MarkExtracting() calls = %d, want the extraction stage entered once before the object is read", len(marks))
	}
	if keys := f.store.requestedKeys(); len(keys) != 1 {
		t.Errorf("Get() keys = %v, want the stored document read once", keys)
	}
	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want no result for an unread document", len(saves))
	}
	if completions := f.documents.extractionCompletions(); len(completions) != 0 {
		t.Errorf("CompleteExtraction() calls = %d, want the summarization stage left unreached", len(completions))
	}
}

func TestRunLeavesNoResultWhenTheContextIsAlreadyCancelled(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.run(ctx)

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want no partial result for a cancelled job", len(saves))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %+v, want no summary committed after a cancellation", completions)
	}
	if failures := f.jobs.recordedFailures(); len(failures) != 0 {
		t.Errorf("Fail() calls = %d, want the cancelled job left for the recovery pass", len(failures))
	}
}

func TestRunLeavesNoResultWhenTheContextIsCancelledDuringExtraction(t *testing.T) {
	f := newFixture(t)
	f.engine.delay = time.Minute
	started := make(chan struct{})
	f.engine.started = started

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		f.run(ctx)
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Extract() never started, want the extraction under way before the cancellation")
	}
	cancel()

	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("run() did not return after the cancellation")
	}

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want no partial result for a cancelled extraction", len(saves))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %+v, want no summary committed after a cancellation", completions)
	}
	if failures := f.jobs.recordedFailures(); len(failures) != 0 {
		t.Errorf("Fail() calls = %d, want the cancelled job left for the recovery pass", len(failures))
	}
}

func TestRunRecordsARetryableFailureWhenTheExtractionExceedsItsTimeout(t *testing.T) {
	f := newFixture(t)
	f.pipeline.timeout = 5 * time.Millisecond
	f.engine.delay = time.Minute
	f.run(context.Background())

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want no result for a timed-out extraction", len(saves))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %+v, want no summary committed after a timeout", completions)
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 {
		t.Fatalf("Fail() calls = %d, want the timeout recorded once for a retry", len(failures))
	}
	if !errors.Is(failures[0].cause, context.DeadlineExceeded) {
		t.Errorf("Fail() cause = %v, want the extraction deadline reported", failures[0].cause)
	}
}

func TestRunAbandonsAJobWhoseLeaseMovedOn(t *testing.T) {
	f := newFixture(t)
	f.engine.delay = 3 * testRenewalInterval
	f.jobs.renewApplied = false
	f.run(context.Background())

	if f.jobs.renewalCount() < 1 {
		t.Error("Renew() was never called, want the lease checked while the job runs")
	}
	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want nothing committed after the lease was lost", len(saves))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %+v, want nothing settled after the lease was lost", completions)
	}
	if failures := f.jobs.recordedFailures(); len(failures) != 0 {
		t.Errorf("Fail() calls = %d, want the unsettlable job abandoned", len(failures))
	}
}

func TestRunLeavesADocumentThatStoppedBeingEligible(t *testing.T) {
	f := newFixture(t)
	f.documents.markExtractingApplied = false
	f.run(context.Background())

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("Save() calls = %d, want nothing committed for an ineligible document", len(saves))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %+v, want nothing settled for an ineligible document", completions)
	}
	if failures := f.jobs.recordedFailures(); len(failures) != 0 {
		t.Errorf("Fail() calls = %d, want an ineligible document left untroubled", len(failures))
	}
}

func TestRunCommitsNothingForADocumentThatEnteredDeletion(t *testing.T) {
	f := newFixture(t)
	f.documents.completeExtractionApplied = false
	f.run(context.Background())

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("SaveInTx() calls = %d, want no result committed for a document under deletion", len(saves))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %+v, want nothing settled for a document under deletion", completions)
	}
	if failures := f.jobs.recordedFailures(); len(failures) != 0 {
		t.Errorf("Fail() calls = %d, want a document under deletion left untroubled", len(failures))
	}
}

func TestRunAbandonsAJobWhoseSummaryCannotBeCommitted(t *testing.T) {
	f := newFixture(t)
	f.summarization.completions.applied = false
	f.run(context.Background())

	if saves := f.contents.saved(); len(saves) != 1 {
		t.Fatalf("Save() calls = %d, want the extraction stored once", len(saves))
	}
	if attempts := f.summarization.engine.recordedRequests(); len(attempts) != 1 {
		t.Errorf("Summarize() calls = %d, want the summarization attempt that could not be committed", len(attempts))
	}
	if failures := f.jobs.recordedFailures(); len(failures) != 0 {
		t.Errorf("Fail() calls = %d, want the unsettled job left for the recovery pass", len(failures))
	}
}

func TestRunLeavesTheRunRunningForAResumeAfterARetryableFailure(t *testing.T) {
	f := newFixture(t)
	f.summarization.engine.err = fmt.Errorf("summarize section 1 of 1 of document %s: %w (%w)",
		testDocumentID, summarization.ErrRateLimited, summarization.ErrRetryable)
	f.run(context.Background())

	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %d, want nothing committed for a retryable failure", len(completions))
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 {
		t.Fatalf("Fail() calls = %d, want the retryable failure recorded once", len(failures))
	}
	if failures[0].permanent {
		t.Error("Fail() was permanent, want the retryable failure requeued")
	}
	if !summarization.IsRetryable(failures[0].cause) {
		t.Errorf("Fail() cause = %v, want the retryable failure reported", failures[0].cause)
	}
	if settled := f.summarization.runs.recordedFailures(); len(settled) != 0 {
		t.Errorf("run Fail() calls = %d, want the run left running for a resume", len(settled))
	}
}

func TestRunSettlesTheRunFailedAfterAPermanentFailure(t *testing.T) {
	f := newFixture(t)
	f.summarization.engine.err = fmt.Errorf("combine the sections of document %s: decode the provider answer: %w",
		testDocumentID, summarizer.ErrInvalidOutput)
	f.run(context.Background())

	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %d, want nothing committed for a permanent failure", len(completions))
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 {
		t.Fatalf("Fail() calls = %d, want the permanent failure recorded once", len(failures))
	}
	if !failures[0].permanent {
		t.Error("Fail() was not permanent, want the job failed on the first attempt")
	}
	if !errors.Is(failures[0].cause, summarizer.ErrInvalidOutput) {
		t.Errorf("Fail() cause = %v, want the permanent failure reported", failures[0].cause)
	}
	settled := f.summarization.runs.recordedFailures()
	if len(settled) != 1 {
		t.Fatalf("run Fail() calls = %d, want the run settled failed once", len(settled))
	}
	if settled[0].runID != testRunID {
		t.Errorf("run Fail() run id = %s, want the run of the job", settled[0].runID)
	}
	if !errors.Is(settled[0].cause, summarizer.ErrInvalidOutput) {
		t.Errorf("run Fail() cause = %v, want the permanent failure recorded", settled[0].cause)
	}
}

func TestRunSettlesNoRunThatCouldNotBeLoaded(t *testing.T) {
	f := newFixture(t)
	f.summarization.engine.err = fmt.Errorf("combine the sections of document %s: decode the provider answer: %w",
		testDocumentID, summarizer.ErrInvalidOutput)
	f.summarization.runs.loadErr = errors.New("the run repository refused the load")
	f.run(context.Background())

	if settled := f.summarization.runs.recordedFailures(); len(settled) != 0 {
		t.Errorf("run Fail() calls = %d, want no run settled for a run that could not be loaded", len(settled))
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 {
		t.Fatalf("Fail() calls = %d, want the permanent failure recorded once", len(failures))
	}
	if !failures[0].permanent {
		t.Error("Fail() was not permanent, want the job failed on the first attempt")
	}
	if !errors.Is(failures[0].cause, summarizer.ErrInvalidOutput) {
		t.Errorf("Fail() cause = %v, want the permanent failure reported", failures[0].cause)
	}
}

func TestRunLeavesTheRunRunningWhenTheSettleFails(t *testing.T) {
	f := newFixture(t)
	f.summarization.engine.err = fmt.Errorf("combine the sections of document %s: decode the provider answer: %w",
		testDocumentID, summarizer.ErrInvalidOutput)
	f.summarization.runs.failErr = errors.New("the run repository refused the settle")
	f.run(context.Background())

	settled := f.summarization.runs.recordedFailures()
	if len(settled) != 1 {
		t.Fatalf("run Fail() calls = %d, want the settle attempted once", len(settled))
	}
	if settled[0].runID != testRunID || !errors.Is(settled[0].cause, summarizer.ErrInvalidOutput) {
		t.Errorf("run Fail() = (%s, %v), want the run of the job and the permanent failure reported",
			settled[0].runID, settled[0].cause)
	}
	failures := f.jobs.recordedFailures()
	if len(failures) != 1 {
		t.Fatalf("Fail() calls = %d, want the permanent failure recorded once", len(failures))
	}
	if !failures[0].permanent {
		t.Error("Fail() was not permanent, want the job failed on the first attempt")
	}
	if !errors.Is(failures[0].cause, summarizer.ErrInvalidOutput) {
		t.Errorf("Fail() cause = %v, want the permanent failure reported", failures[0].cause)
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %d, want nothing committed for a permanent failure", len(completions))
	}
}

func TestLoadChunksReadsTheStoredResultAndMapsTheContentsSentinelsToAnUnavailableDocument(t *testing.T) {
	f := newFixture(t)
	job := claimedJob()

	chunks, err := f.pipeline.loadChunks(context.Background(), job)
	if err != nil {
		t.Fatalf("loadChunks() error = %v", err)
	}
	if len(chunks) != 2 {
		t.Fatalf("loadChunks() chunks = %d, want the two stored chunks", len(chunks))
	}
	if chunks[0].Index != 1 || chunks[0].Text != testExtractedFirstPage {
		t.Errorf("loadChunks() first chunk = (%d, %q), want the first stored chunk", chunks[0].Index, chunks[0].Text)
	}

	f.contents.result = nil
	if _, err := f.pipeline.loadChunks(context.Background(), job); !errors.Is(err, errDocumentUnavailable) {
		t.Errorf("loadChunks() without a stored result error = %v, want the document reported unavailable", err)
	}

	f.contents.result = extractedContent()
	f.contents.err = contents.ErrDocumentNotFound
	if _, err := f.pipeline.loadChunks(context.Background(), job); !errors.Is(err, errDocumentUnavailable) {
		t.Errorf("loadChunks() for a document that no longer exists error = %v, want the document reported unavailable", err)
	}
}

func TestRunDoesNotSummarizeADocumentThatStoppedBeingEligible(t *testing.T) {
	f := newFixture(t)
	f.documents.completeExtractionApplied = false
	f.run(context.Background())

	if saves := f.contents.saved(); len(saves) != 0 {
		t.Errorf("SaveInTx() calls = %d, want nothing stored for a document that left the lifecycle", len(saves))
	}
	if attempts := f.summarization.engine.recordedRequests(); len(attempts) != 0 {
		t.Errorf("Summarize() calls = %d, want no attempt for a document that left the lifecycle", len(attempts))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %d, want nothing settled for an ineligible document", len(completions))
	}
	if failures := f.jobs.recordedFailures(); len(failures) != 0 {
		t.Errorf("Fail() calls = %d, want the ineligible document left untroubled", len(failures))
	}
}

func TestRunCommitsNoSummaryForAWorkerThatLostItsLeaseMidFlight(t *testing.T) {
	f := newFixture(t)
	f.summarization.engine.delay = 3 * testRenewalInterval
	f.jobs.renewApplied = false
	f.run(context.Background())

	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %d, want nothing committed after the lease was lost", len(completions))
	}
	if failures := f.jobs.recordedFailures(); len(failures) != 0 {
		t.Errorf("Fail() calls = %d, want the unsettlable job abandoned", len(failures))
	}
}

func TestNewPipelineRefusesUnboundedConfiguration(t *testing.T) {
	f := newFixture(t)

	cases := []struct {
		name   string
		limits extraction.Limits
		timeout,
		renewal time.Duration
	}{
		{name: "no byte cap", limits: extraction.Limits{MaxPages: testMaxPages}, timeout: testExtractionTimeout, renewal: testRenewalInterval},
		{name: "no page cap", limits: extraction.Limits{MaxBytes: testMaxBytes}, timeout: testExtractionTimeout, renewal: testRenewalInterval},
		{name: "no timeout", limits: testLimits(), timeout: 0, renewal: testRenewalInterval},
		{name: "no renewal interval", limits: testLimits(), timeout: testExtractionTimeout, renewal: 0},
	}
	for _, testCase := range cases {
		if _, err := newPipeline(f.logger, f.jobs, f.documents, f.contents, f.store, f.engine, f.stage(),
			testCase.limits, testCase.timeout, testCase.renewal); err == nil {
			t.Errorf("newPipeline() with %s error = nil, want a rejection", testCase.name)
		}
	}

	for _, missing := range []struct {
		name    string
		build   func() (*pipeline, error)
		wantNil bool
	}{
		{name: "logger", build: func() (*pipeline, error) {
			return newPipeline(nil, f.jobs, f.documents, f.contents, f.store, f.engine, f.stage(), testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
		{name: "jobs", build: func() (*pipeline, error) {
			return newPipeline(f.logger, nil, f.documents, f.contents, f.store, f.engine, f.stage(), testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
		{name: "documents", build: func() (*pipeline, error) {
			return newPipeline(f.logger, f.jobs, nil, f.contents, f.store, f.engine, f.stage(), testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
		{name: "contents", build: func() (*pipeline, error) {
			return newPipeline(f.logger, f.jobs, f.documents, nil, f.store, f.engine, f.stage(), testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
		{name: "store", build: func() (*pipeline, error) {
			return newPipeline(f.logger, f.jobs, f.documents, f.contents, nil, f.engine, f.stage(), testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
		{name: "extraction", build: func() (*pipeline, error) {
			return newPipeline(f.logger, f.jobs, f.documents, f.contents, f.store, nil, f.stage(), testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
		{name: "summarization engine", build: func() (*pipeline, error) {
			stage := f.stage()
			stage.engine = nil

			return newPipeline(f.logger, f.jobs, f.documents, f.contents, f.store, f.engine, stage, testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
		{name: "summarization runs", build: func() (*pipeline, error) {
			stage := f.stage()
			stage.runs = nil

			return newPipeline(f.logger, f.jobs, f.documents, f.contents, f.store, f.engine, stage, testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
		{name: "summary completion", build: func() (*pipeline, error) {
			stage := f.stage()
			stage.completions = nil

			return newPipeline(f.logger, f.jobs, f.documents, f.contents, f.store, f.engine, stage, testLimits(), testExtractionTimeout, testRenewalInterval)
		}},
	} {
		_, err := missing.build()
		if err == nil {
			t.Errorf("newPipeline() without %s error = nil, want a rejection", missing.name)
		}
	}
}

func testLimits() extraction.Limits {
	return extraction.Limits{MaxBytes: testMaxBytes, MaxPages: testMaxPages}
}

func (f *fixture) stage() summarizationStage {
	return summarizationStage{
		engine:      f.summarization.engine,
		runs:        f.summarization.runs,
		completions: f.summarization.completions,
	}
}

func TestReadBoundedReadsADocumentThatFitsAndRefusesOneThatDoesNot(t *testing.T) {
	content, err := readBounded(strings.NewReader(testStoredDocument), int64(len(testStoredDocument)))
	if err != nil {
		t.Fatalf("readBounded() error = %v", err)
	}
	if string(content) != testStoredDocument {
		t.Errorf("readBounded() = %q, want the stored document", content)
	}

	if _, err := readBounded(strings.NewReader(testStoredDocument), int64(len(testStoredDocument))-1); !errors.Is(err, extraction.ErrSizeExceeded) {
		t.Errorf("readBounded() past the cap error = %v, want extraction.ErrSizeExceeded", err)
	}

	readErr := errors.New("the object stream failed")
	if _, err := readBounded(errorReader{err: readErr}, testMaxBytes); !errors.Is(err, readErr) {
		t.Errorf("readBounded() with a failing stream error = %v, want the stream failure reported", err)
	}
}

func TestExtractorNameDropsTheLeadingDot(t *testing.T) {
	if name := extractorName(".pdf"); name != "pdf" {
		t.Errorf("extractorName(%q) = %q, want pdf", ".pdf", name)
	}
}

const (
	callMarkExtracting = "MarkExtracting"
	callGetObject      = "Get"
)

type callOrder struct {
	mu    sync.Mutex
	calls []string
}

func (o *callOrder) record(call string) {
	if o == nil {
		return
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	o.calls = append(o.calls, call)
}

func (o *callOrder) recorded() []string {
	o.mu.Lock()
	defer o.mu.Unlock()

	return append([]string(nil), o.calls...)
}

type fakeJobQueue struct {
	mu sync.Mutex

	claims   int
	renews   int
	failures []failCall
	outcomes []claimOutcome

	claimsGranted int
	granted       int
	claimErr      error
	renewApplied  bool
	renewErr      error
}

type failCall struct {
	documentID uuid.UUID
	leaseToken uuid.UUID
	cause      error
	permanent  bool
}

type claimOutcome struct {
	err error
}

func (f *fakeJobQueue) Claim(context.Context) (*jobs.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.claims++
	err := f.claimErr
	if err == nil {
		switch {
		case f.claimsGranted <= 0:
			err = fmt.Errorf("claim a processing job: %w", jobs.ErrNoEligibleJob)
		default:
			f.claimsGranted--
			f.granted++
		}
	}
	f.outcomes = append(f.outcomes, claimOutcome{err: err})
	if err != nil {
		return nil, err
	}

	return claimedJob(), nil
}

func (f *fakeJobQueue) Renew(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.renews++

	return f.renewApplied, f.renewErr
}

func (f *fakeJobQueue) Fail(ctx context.Context, documentID, leaseToken uuid.UUID, cause error) (bool, error) {
	return f.recordFailure(ctx, documentID, leaseToken, cause, false)
}

func (f *fakeJobQueue) FailPermanently(ctx context.Context, documentID, leaseToken uuid.UUID, cause error) (bool, error) {
	return f.recordFailure(ctx, documentID, leaseToken, cause, true)
}

func (f *fakeJobQueue) recordFailure(ctx context.Context, documentID, leaseToken uuid.UUID, cause error, permanent bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return false, err
	}
	f.failures = append(f.failures, failCall{
		documentID: documentID,
		leaseToken: leaseToken,
		cause:      cause,
		permanent:  permanent,
	})

	return true, nil
}

func (f *fakeJobQueue) claimCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.claims
}

func (f *fakeJobQueue) answeredClaims() []error {
	f.mu.Lock()
	defer f.mu.Unlock()

	outcomes := make([]error, len(f.outcomes))
	for index, outcome := range f.outcomes {
		outcomes[index] = outcome.err
	}

	return outcomes
}

func (f *fakeJobQueue) grantedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.granted
}

func (f *fakeJobQueue) renewalCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.renews
}

func (f *fakeJobQueue) recordedFailures() []failCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]failCall(nil), f.failures...)
}

type fakeDocumentRepository struct {
	mu sync.Mutex

	marks                     []uuid.UUID
	completions               []extractionCompletion
	order                     *callOrder
	markExtractingApplied     bool
	markExtractingErr         error
	completeExtractionApplied bool
	completeExtractionErr     error
}

type extractionCompletion struct {
	userID     uuid.UUID
	documentID uuid.UUID
	leaseToken uuid.UUID
}

func (f *fakeDocumentRepository) MarkExtracting(ctx context.Context, _, _, _ uuid.UUID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return false, err
	}
	f.marks = append(f.marks, testDocumentID)
	f.order.record(callMarkExtracting)

	return f.markExtractingApplied, f.markExtractingErr
}

func (f *fakeDocumentRepository) CompleteExtraction(ctx context.Context, userID, documentID, leaseToken uuid.UUID, complete documents.ExtractionCompleteFunc) (bool, error) {
	f.mu.Lock()
	if err := ctx.Err(); err != nil {
		f.mu.Unlock()

		return false, err
	}
	f.completions = append(f.completions, extractionCompletion{
		userID:     userID,
		documentID: documentID,
		leaseToken: leaseToken,
	})
	applied, err := f.completeExtractionApplied, f.completeExtractionErr
	f.mu.Unlock()

	if err != nil {
		return false, err
	}
	if !applied {
		return false, nil
	}
	if complete != nil {
		if err := complete(ctx, nil); err != nil {
			return false, err
		}
	}

	return true, nil
}

func (f *fakeDocumentRepository) markedExtracting() []uuid.UUID {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]uuid.UUID(nil), f.marks...)
}

func (f *fakeDocumentRepository) extractionCompletions() []extractionCompletion {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]extractionCompletion(nil), f.completions...)
}

type fakeContentRepository struct {
	mu     sync.Mutex
	saves  []savedResult
	result *contents.Result
	err    error
}

type savedResult struct {
	userID     uuid.UUID
	documentID uuid.UUID
	params     contents.SaveParams
}

func (f *fakeContentRepository) SaveInTx(ctx context.Context, _ pgx.Tx, userID, documentID uuid.UUID, params contents.SaveParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if f.err != nil {
		return f.err
	}
	f.saves = append(f.saves, savedResult{userID: userID, documentID: documentID, params: params})

	return nil
}

func (f *fakeContentRepository) Read(ctx context.Context, _, _ uuid.UUID) (*contents.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.result == nil {
		return nil, fmt.Errorf("read extraction result: %w", contents.ErrNotFound)
	}

	return f.result, nil
}

func (f *fakeContentRepository) saved() []savedResult {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]savedResult(nil), f.saves...)
}

type fakeObjectStore struct {
	mu       sync.Mutex
	content  []byte
	keyCalls []string
	err      error
	order    *callOrder
}

func (f *fakeObjectStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	f.mu.Lock()
	f.keyCalls = append(f.keyCalls, key)
	f.order.record(callGetObject)
	content := f.content
	f.mu.Unlock()

	if f.err != nil {
		return nil, f.err
	}

	return io.NopCloser(bytes.NewReader(content)), nil
}

func (f *fakeObjectStore) requestedKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.keyCalls...)
}

func (*fakeObjectStore) Put(context.Context, string, string, int64, io.Reader) error {
	return errors.New("the pipeline never writes an object")
}

func (*fakeObjectStore) Delete(context.Context, string) error {
	return errors.New("the pipeline never deletes an object")
}

func (*fakeObjectStore) Exists(context.Context, string) (bool, error) {
	return false, errors.New("the pipeline never asks whether an object exists")
}

type fakeEngine struct {
	result  extraction.Result
	err     error
	delay   time.Duration
	started chan struct{}

	mu         sync.Mutex
	callCount  int
	extensions []string
	limits     extraction.Limits
	size       int64
}

func (f *fakeEngine) Extract(ctx context.Context, extension string, reader io.ReaderAt, size int64, limits extraction.Limits) (extraction.Result, error) {
	if err := ctx.Err(); err != nil {
		return extraction.Result{}, err
	}

	f.mu.Lock()
	f.callCount++
	f.extensions = append(f.extensions, extension)
	f.limits = limits
	f.size = size
	delay := f.delay
	started := f.started
	f.started = nil
	f.mu.Unlock()

	if started != nil {
		close(started)
	}
	if delay > 0 {
		select {
		case <-ctx.Done():
			return extraction.Result{}, ctx.Err()
		case <-time.After(delay):
		}
	}
	if f.err != nil {
		return extraction.Result{}, f.err
	}

	return f.result, nil
}

func (f *fakeEngine) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.callCount
}

func (f *fakeEngine) recordedExtensions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.extensions...)
}

func (f *fakeEngine) recordedLimits() (extraction.Limits, int64) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.limits, f.size
}

type errorReader struct {
	err error
}

func (r errorReader) Read([]byte) (int, error) {
	return 0, r.err
}

type fakeSummarizationEngine struct {
	result  summarizer.Result
	err     error
	delay   time.Duration
	started chan struct{}

	mu       sync.Mutex
	requests []summarizer.Request
}

func (f *fakeSummarizationEngine) Summarize(ctx context.Context, request summarizer.Request) (summarizer.Result, error) {
	if err := ctx.Err(); err != nil {
		return summarizer.Result{}, err
	}

	f.mu.Lock()
	f.requests = append(f.requests, request)
	delay := f.delay
	started := f.started
	f.started = nil
	f.mu.Unlock()

	if started != nil {
		close(started)
	}
	if delay > 0 {
		select {
		case <-ctx.Done():
			return summarizer.Result{}, ctx.Err()
		case <-time.After(delay):
		}
	}
	if f.err != nil {
		return summarizer.Result{}, f.err
	}

	return f.result, nil
}

func (f *fakeSummarizationEngine) recordedRequests() []summarizer.Request {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]summarizer.Request(nil), f.requests...)
}

type runFailure struct {
	runID uuid.UUID
	cause error
}

type fakeRunStore struct {
	run *summaries.Run

	loadErr error
	failErr error

	mu       sync.Mutex
	loads    int
	failures []runFailure
}

func (f *fakeRunStore) CreateOrLoad(context.Context, summaries.CreateRunParams) (*summaries.Run, error) {
	return f.run, nil
}

func (f *fakeRunStore) Sections(context.Context, uuid.UUID) ([]summaries.SectionSummary, error) {
	return nil, nil
}

func (f *fakeRunStore) AppendSection(context.Context, summaries.AppendSectionParams) (*summaries.SectionSummary, error) {
	return &summaries.SectionSummary{}, nil
}

func (f *fakeRunStore) Restart(context.Context, summaries.CreateRunParams) (*summaries.Run, error) {
	return f.run, nil
}

func (f *fakeRunStore) Fail(_ context.Context, runID uuid.UUID, cause error) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.failures = append(f.failures, runFailure{runID: runID, cause: cause})

	return f.failErr
}

func (f *fakeRunStore) LoadByJob(context.Context, uuid.UUID) (*summaries.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.loads++
	if f.loadErr != nil {
		return nil, f.loadErr
	}
	if f.run == nil {
		return nil, fmt.Errorf("load summarization run: %w", summaries.ErrRunNotFound)
	}

	return f.run, nil
}

func (f *fakeRunStore) recordedFailures() []runFailure {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]runFailure(nil), f.failures...)
}

type fakeCompletionStore struct {
	applied bool
	err     error

	mu     sync.Mutex
	params []completionParams
}

func (f *fakeCompletionStore) Complete(_ context.Context, params completionParams) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.params = append(f.params, params)

	return f.applied, f.err
}

func (f *fakeCompletionStore) recordedCompletions() []completionParams {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]completionParams(nil), f.params...)
}
