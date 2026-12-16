package summarizer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarization"
)

// validSummaryJSON is a provider answer that satisfies the structured summary contract.
const validSummaryJSON = `{"overview":"overview","key_points":["point"],"important_findings":["finding"],` +
	`"conclusions":["conclusion"],"notable_details":["detail"]}`

// maxSummaryEntries mirrors the per-array entry bound the summary repository validates under.
const maxSummaryEntries = 100

// wantSummary is the normalized form of validSummaryJSON.
var wantSummary = summaries.StructuredSummary{
	Overview:          "overview",
	KeyPoints:         []string{"point"},
	ImportantFindings: []string{"finding"},
	Conclusions:       []string{"conclusion"},
	NotableDetails:    []string{"detail"},
}

func TestSummarizeSinglePassesContentWithinTheBudget(t *testing.T) {
	provider := &fakeProvider{script: []scriptedCall{{result: providerResult(validSummaryJSON, tokenCounts(10, 5, 15))}}}
	store := &fakeRunStore{}
	engine := newTestEngine(t, provider, store, testConfig())

	result, err := engine.Summarize(context.Background(), testRequest(
		chunk(1, page(1), "one"),
		chunk(2, page(2), "two"),
		chunk(3, page(3), "three"),
	))
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}

	if len(provider.calls) != 1 {
		t.Fatalf("provider calls = %d, want a single call for content within budget", len(provider.calls))
	}
	if len(store.appended) != 0 {
		t.Errorf("appended sections = %d, want no section for content within budget", len(store.appended))
	}
	if !reflect.DeepEqual(result.Summary, wantSummary) {
		t.Errorf("Summary = %+v, want %+v", result.Summary, wantSummary)
	}
	if result.Sections != 1 || result.ReusedSections != 0 {
		t.Errorf("sections = (%d, %d), want (1, 0)", result.Sections, result.ReusedSections)
	}
	if result.RunID != store.run.ID {
		t.Errorf("RunID = %s, want the run the engine created %s", result.RunID, store.run.ID)
	}
	if result.Model != "test-model" {
		t.Errorf("Model = %q, want the model of the provider answer", result.Model)
	}
	if !reflect.DeepEqual(result.InputTokens, tokenCount(10)) ||
		!reflect.DeepEqual(result.OutputTokens, tokenCount(5)) ||
		!reflect.DeepEqual(result.TotalTokens, tokenCount(15)) {
		t.Errorf("tokens = (%v, %v, %v), want (10, 5, 15)", result.InputTokens, result.OutputTokens, result.TotalTokens)
	}
	if result.DurationMs < 0 {
		t.Errorf("DurationMs = %d, want a non-negative duration", result.DurationMs)
	}

	call := provider.calls[0]
	if call.MaxInputTokens != 1000 || call.MaxOutputTokens != 200 {
		t.Errorf("request budgets = (%d, %d), want the configured (1000, 200)", call.MaxInputTokens, call.MaxOutputTokens)
	}
	if call.SystemPrompt != documentSystemPrompt {
		t.Errorf("system prompt = %q, want the whole-document prompt", call.SystemPrompt)
	}
	assertPromptDelimitsText(t, call.UserPrompt, "one\n\ntwo\n\nthree")
}

func TestSectionInputBudgetReservesThePromptOutputAndMargin(t *testing.T) {
	if got := sectionInputBudget(1000, 100, 50, 25); got != 825 {
		t.Errorf("sectionInputBudget(1000, 100, 50, 25) = %d, want 825", got)
	}
	if got := sectionInputBudget(175, 100, 50, 25); got != 0 {
		t.Errorf("sectionInputBudget(175, 100, 50, 25) = %d, want 0 once the reserves exceed the budget", got)
	}

	// At the boundary the content is one section, and one estimated token more forces a split.
	within, err := splitSections([]Chunk{chunk(1, nil, strings.Repeat("a", 413)), chunk(2, nil, strings.Repeat("b", 412))},
		825, 1, DefaultMaxSections)
	if err != nil {
		t.Fatalf("splitSections() at the boundary error = %v", err)
	}
	if len(within) != 1 {
		t.Errorf("sections at the boundary = %d, want 1", len(within))
	}

	beyond, err := splitSections([]Chunk{chunk(1, nil, strings.Repeat("a", 413)), chunk(2, nil, strings.Repeat("b", 413))},
		825, 1, DefaultMaxSections)
	if err != nil {
		t.Fatalf("splitSections() past the boundary error = %v", err)
	}
	if len(beyond) != 2 {
		t.Errorf("sections past the boundary = %d, want 2", len(beyond))
	}
}

func TestEstimateTokensRoundsUp(t *testing.T) {
	for _, tc := range []struct {
		characters int
		want       int
	}{
		{characters: 0, want: 0},
		{characters: 4, want: 1},
		{characters: 5, want: 2},
		{characters: 8, want: 2},
	} {
		if got := estimateTokens(tc.characters, DefaultCharactersPerToken); got != tc.want {
			t.Errorf("estimateTokens(%d, %d) = %d, want %d",
				tc.characters, DefaultCharactersPerToken, got, tc.want)
		}
	}
}

func TestSplitSectionsKeepsChunkOrderAndNeverDropsContent(t *testing.T) {
	chunks := []Chunk{
		chunk(1, page(1), "one "),
		chunk(2, page(2), "two "),
		chunk(3, page(3), "three "),
		chunk(4, page(4), "four"),
	}

	sections, err := splitSections(chunks, 10, 1, DefaultMaxSections)
	if err != nil {
		t.Fatalf("splitSections() error = %v", err)
	}
	if len(sections) != 2 {
		t.Fatalf("sections = %d, want 2", len(sections))
	}
	if got, want := sectionTexts(sections), "one \n\ntwo \n\nthree \n\nfour"; got != want {
		t.Errorf("section texts = %q, want %q", got, want)
	}
	if got, want := sectionIndices(sections), [][]int32{{1, 2}, {3, 4}}; !reflect.DeepEqual(got, want) {
		t.Errorf("section chunk indices = %v, want %v", got, want)
	}
}

func TestSplitSectionsBreaksAtAPageBoundaryItAlreadyReaches(t *testing.T) {
	// The budget stops after two chunks, which is the boundary between page one and page two.
	sections, err := splitSections(pagedChunksOfLength(8, 1, 1, 2, 2, 2), 25, 1, DefaultMaxSections)
	if err != nil {
		t.Fatalf("splitSections() error = %v", err)
	}
	if got, want := sectionIndices(sections), [][]int32{{1, 2}, {3, 4, 5}}; !reflect.DeepEqual(got, want) {
		t.Errorf("section chunk indices = %v, want %v", got, want)
	}
}

func TestSplitSectionsMovesABreakInsideAPageBackToThePage(t *testing.T) {
	// The budget stops inside page two, so page two travels whole instead of being cut in half.
	sections, err := splitSections(pagedChunksOfLength(8, 1, 2, 2, 2), 25, 1, DefaultMaxSections)
	if err != nil {
		t.Fatalf("splitSections() error = %v", err)
	}
	if got, want := sectionIndices(sections), [][]int32{{1}, {2, 3, 4}}; !reflect.DeepEqual(got, want) {
		t.Errorf("section chunk indices = %v, want %v", got, want)
	}
	for _, section := range sections {
		if len(section.chunks) == 0 {
			t.Error("section chunks = 0, want no empty section")
		}
	}
}

func TestSplitSectionsGivesAnOversizedChunkItsOwnSection(t *testing.T) {
	oversized := strings.Repeat("x", 50)
	sections, err := splitSections([]Chunk{chunk(1, page(1), oversized), chunk(2, page(2), "small")}, 10, 1, DefaultMaxSections)
	if err != nil {
		t.Fatalf("splitSections() error = %v", err)
	}
	if len(sections) != 2 {
		t.Fatalf("sections = %d, want 2", len(sections))
	}
	if sections[0].text() != oversized {
		t.Errorf("first section text length = %d, want the oversized chunk whole at %d",
			len(sections[0].text()), len(oversized))
	}
}

func TestSplitSectionsRefusesContentBeyondTheMaximumSectionCount(t *testing.T) {
	chunks := make([]Chunk, 0, 5)
	for index := 1; index <= 5; index++ {
		chunks = append(chunks, chunk(index, nil, strings.Repeat("a", 4)))
	}

	if _, err := splitSections(chunks, 10, 1, 2); !errors.Is(err, ErrTooManySections) {
		t.Errorf("splitSections() error = %v, want ErrTooManySections", err)
	}
}

func TestSummarizeStoresEverySectionInOrderBeforeTheNextBegins(t *testing.T) {
	provider := &fakeProvider{script: []scriptedCall{
		{result: providerResult("note one", nil)},
		{result: providerResult("note two", nil)},
		{result: providerResult("note three", nil)},
		{result: providerResult(validSummaryJSON, nil)},
	}}
	store := &fakeRunStore{}
	engine := newTestEngine(t, provider, store, testConfig())

	result, err := engine.Summarize(context.Background(), testRequest(
		chunk(1, page(1), strings.Repeat("a", 300)),
		chunk(2, page(2), strings.Repeat("b", 300)),
		chunk(3, page(3), strings.Repeat("c", 300)),
		chunk(4, page(4), strings.Repeat("d", 300)),
		chunk(5, page(5), strings.Repeat("e", 300)),
	))
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}

	if len(provider.calls) != 4 {
		t.Fatalf("provider calls = %d, want three sections and one combination", len(provider.calls))
	}
	indices := make([]int, 0, len(store.appended))
	for _, appended := range store.appended {
		indices = append(indices, appended.SectionIndex)
	}
	if want := []int{1, 2, 3}; !reflect.DeepEqual(indices, want) {
		t.Errorf("appended section indices = %v, want %v", indices, want)
	}
	for position, want := range [][]int32{{1, 2}, {3, 4}, {5}} {
		if !reflect.DeepEqual(store.appended[position].SourceChunkIndices, want) {
			t.Errorf("appended source chunk indices at %d = %v, want %v",
				position, store.appended[position].SourceChunkIndices, want)
		}
	}
	if result.Sections != 3 || result.ReusedSections != 0 {
		t.Errorf("sections = (%d, %d), want (3, 0)", result.Sections, result.ReusedSections)
	}
	for _, call := range provider.calls[:3] {
		if call.MaxOutputTokens != 60 {
			t.Errorf("section output tokens = %d, want the configured section budget of 60", call.MaxOutputTokens)
		}
	}
	assertPromptDelimitsText(t, provider.calls[0].UserPrompt, strings.Repeat("a", 300))
	combine := provider.calls[3]
	if combine.MaxOutputTokens != 200 {
		t.Errorf("combination output tokens = %d, want the configured output budget of 200", combine.MaxOutputTokens)
	}
	for _, note := range []string{"note one", "note two", "note three"} {
		if !strings.Contains(combine.UserPrompt, note) {
			t.Errorf("combination prompt is missing %q", note)
		}
	}
	assertPromptDelimitsText(t, combine.UserPrompt, "[Section 1]")
}

func TestSummarizeResumesTheContiguousStoredPrefix(t *testing.T) {
	request := testRequest(
		chunk(1, page(1), strings.Repeat("a", 300)),
		chunk(2, page(2), strings.Repeat("b", 300)),
		chunk(3, page(3), strings.Repeat("c", 300)),
		chunk(4, page(4), strings.Repeat("d", 300)),
		chunk(5, page(5), strings.Repeat("e", 300)),
	)

	first := &fakeProvider{script: []scriptedCall{
		{result: providerResult("note one", nil)},
		{result: providerResult("note two", nil)},
		{err: fmt.Errorf("provider is temporarily unavailable: %w (%w)",
			summarization.ErrProviderUnavailable, summarization.ErrRetryable)},
	}}
	firstStore := &fakeRunStore{}
	if _, err := newTestEngine(t, first, firstStore, testConfig()).Summarize(context.Background(), request); err == nil {
		t.Fatal("Summarize() error = nil, want the attempt to stop on the provider failure")
	}
	if len(firstStore.appended) != 2 {
		t.Fatalf("appended sections = %d, want the two finished sections stored", len(firstStore.appended))
	}
	if firstStore.run.Status != statusRunning {
		t.Errorf("run status = %q, want the run left running for the resume", firstStore.run.Status)
	}
	if len(firstStore.failedWith) != 0 {
		t.Errorf("recorded failures = %d, want the run left running for the resume", len(firstStore.failedWith))
	}

	second := &fakeProvider{script: []scriptedCall{
		{result: providerResult("note three", nil)},
		{result: providerResult(validSummaryJSON, nil)},
	}}
	result, err := newTestEngine(t, second, firstStore, testConfig()).Summarize(context.Background(), request)
	if err != nil {
		t.Fatalf("Summarize() on the resume error = %v", err)
	}

	if len(second.calls) != 2 {
		t.Fatalf("provider calls on the resume = %d, want the remaining section and the combination", len(second.calls))
	}
	if !strings.Contains(second.calls[0].UserPrompt, "Section 3 of 3") {
		t.Errorf("first call of the resume prompt = %q, want section 3 of 3", second.calls[0].UserPrompt)
	}
	if len(firstStore.appended) != 3 {
		t.Errorf("appended sections after the resume = %d, want 3", len(firstStore.appended))
	}
	if result.Sections != 3 || result.ReusedSections != 2 {
		t.Errorf("sections = (%d, %d), want (3, 2)", result.Sections, result.ReusedSections)
	}
	for _, note := range []string{"note one", "note two", "note three"} {
		if !strings.Contains(second.calls[1].UserPrompt, note) {
			t.Errorf("combination prompt of the resume is missing %q", note)
		}
	}
}

func TestSummarizeDiscardsARunWhoseContentChanged(t *testing.T) {
	store := seededRunStore(t, "stale-fingerprint",
		storedSection(1, []int32{1, 2}, "stale note"),
		storedSection(2, []int32{3, 4}, "stale note"),
	)
	provider := sectionedProvider()
	engine := newTestEngine(t, provider, store, testConfig())

	result, err := engine.Summarize(context.Background(), testRequest(
		chunk(1, page(1), strings.Repeat("a", 300)),
		chunk(2, page(2), strings.Repeat("b", 300)),
		chunk(3, page(3), strings.Repeat("c", 300)),
		chunk(4, page(4), strings.Repeat("d", 300)),
		chunk(5, page(5), strings.Repeat("e", 300)),
	))
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}

	if store.restarts != 1 {
		t.Errorf("restarts = %d, want 1", store.restarts)
	}
	if len(store.failedWith) != 1 || !errors.Is(store.failedWith[0], ErrContentChanged) {
		t.Errorf("recorded failures = %v, want one cause wrapping ErrContentChanged", store.failedWith)
	}
	if store.run.ContentFingerprint == "stale-fingerprint" {
		t.Error("run fingerprint = the stale one, want the freshly computed fingerprint")
	}
	if len(provider.calls) != 4 {
		t.Errorf("provider calls = %d, want every section summarized again after the restart", len(provider.calls))
	}
	if result.Sections != 3 || result.ReusedSections != 0 {
		t.Errorf("sections = (%d, %d), want (3, 0)", result.Sections, result.ReusedSections)
	}
}

func TestSummarizeRestartsWhenTheStoredSectionsDoNotBackThePlan(t *testing.T) {
	request := testRequest(
		chunk(1, page(1), strings.Repeat("a", 300)),
		chunk(2, page(2), strings.Repeat("b", 300)),
		chunk(3, page(3), strings.Repeat("c", 300)),
		chunk(4, page(4), strings.Repeat("d", 300)),
		chunk(5, page(5), strings.Repeat("e", 300)),
	)

	for name, stored := range map[string][]summaries.SectionSummary{
		"gap in the stored indices": {
			storedSection(1, []int32{1, 2}, "stale note"),
			storedSection(3, []int32{5}, "stale note"),
		},
		"chunk indices the plan does not cover": {
			storedSection(1, []int32{1}, "stale note"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := seededRunStore(t, ContentFingerprint(request.Chunks), stored...)
			provider := sectionedProvider()
			if _, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), request); err != nil {
				t.Fatalf("Summarize() error = %v", err)
			}

			if store.restarts != 1 {
				t.Errorf("restarts = %d, want 1", store.restarts)
			}
			if len(store.failedWith) != 1 || !errors.Is(store.failedWith[0], ErrStaleSections) {
				t.Errorf("recorded failures = %v, want one cause wrapping ErrStaleSections", store.failedWith)
			}
			if len(provider.calls) != 4 {
				t.Errorf("provider calls = %d, want every section summarized again after the restart", len(provider.calls))
			}
		})
	}
}

func TestSummarizeRejectsInvalidProviderOutput(t *testing.T) {
	// One entry past the per-field bound, which normalization counts after deduplication.
	overLimit := make([]string, 0, maxSummaryEntries+1)
	for index := 1; index <= maxSummaryEntries+1; index++ {
		overLimit = append(overLimit, fmt.Sprintf("point-%d", index))
	}
	overLimitJSON, err := json.Marshal(map[string]any{
		"overview":           "overview",
		"key_points":         overLimit,
		"important_findings": []string{},
		"conclusions":        []string{},
		"notable_details":    []string{},
	})
	if err != nil {
		t.Fatalf("marshal the over-limit provider answer: %v", err)
	}

	for name, text := range map[string]string{
		"not JSON":                      "not a structured summary",
		"a missing array field":         `{"overview":"overview","key_points":null,"important_findings":[],"conclusions":[],"notable_details":[]}`,
		"a blank overview":              `{"overview":"  ","key_points":[],"important_findings":[],"conclusions":[],"notable_details":[]}`,
		"no arrays at all":              `{"overview":"overview"}`,
		"an overview of the wrong type": `{"overview":42,"key_points":[],"important_findings":[],"conclusions":[],"notable_details":[]}`,
		"an array of the wrong type":    `{"overview":"overview","key_points":"one","important_findings":[],"conclusions":[],"notable_details":[]}`,
		"an array past the entry limit": string(overLimitJSON),
	} {
		t.Run(name, func(t *testing.T) {
			provider := &fakeProvider{script: []scriptedCall{{result: providerResult(text, nil)}}}
			store := &fakeRunStore{}
			result, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), testRequest(
				chunk(1, page(1), "one"),
				chunk(2, page(2), "two"),
			))
			if !errors.Is(err, ErrInvalidOutput) {
				t.Errorf("Summarize() error = %v, want ErrInvalidOutput", err)
			}
			if !reflect.DeepEqual(result, Result{}) {
				t.Errorf("result = %+v, want no summary persisted", result)
			}
			if len(provider.calls) != 1 {
				t.Errorf("provider calls = %d, want one", len(provider.calls))
			}
		})
	}
}

func TestSummarizeRejectsInvalidCombinationOutputAndKeepsTheSections(t *testing.T) {
	request := testRequest(
		chunk(1, page(1), strings.Repeat("a", 300)),
		chunk(2, page(2), strings.Repeat("b", 300)),
		chunk(3, page(3), strings.Repeat("c", 300)),
		chunk(4, page(4), strings.Repeat("d", 300)),
		chunk(5, page(5), strings.Repeat("e", 300)),
	)
	provider := sectionedProvider()
	provider.script[3] = scriptedCall{result: providerResult("not a structured summary", nil)}
	store := &fakeRunStore{}

	if _, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), request); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("Summarize() error = %v, want ErrInvalidOutput", err)
	}
	if len(store.appended) != 3 {
		t.Errorf("appended sections = %d, want the finished sections kept for the resume", len(store.appended))
	}
	if store.run.Status != statusRunning {
		t.Errorf("run status = %q, want the run left running for the resume", store.run.Status)
	}
}

func TestSummarizeFailsOnEmptyContentWithoutAProviderCall(t *testing.T) {
	for name, chunks := range map[string][]Chunk{
		"no chunks":         nil,
		"blank chunk texts": {chunk(1, page(1), "   "), chunk(2, page(2), "\n\t")},
	} {
		t.Run(name, func(t *testing.T) {
			provider := &fakeProvider{}
			store := &fakeRunStore{}
			request := testRequest(chunks...)
			if _, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), request); !errors.Is(err, ErrEmptyContent) {
				t.Errorf("Summarize() error = %v, want ErrEmptyContent", err)
			}
			if len(provider.calls) != 0 {
				t.Errorf("provider calls = %d, want none", len(provider.calls))
			}
			if store.run != nil {
				t.Error("run = created, want no run for content that cannot be summarized")
			}
		})
	}
}

func TestSummarizeStopsOnRetryableFailureAndKeepsTheRunRunning(t *testing.T) {
	request := testRequest(
		chunk(1, page(1), strings.Repeat("a", 300)),
		chunk(2, page(2), strings.Repeat("b", 300)),
		chunk(3, page(3), strings.Repeat("c", 300)),
		chunk(4, page(4), strings.Repeat("d", 300)),
		chunk(5, page(5), strings.Repeat("e", 300)),
	)
	provider := &fakeProvider{script: []scriptedCall{
		{result: providerResult("note one", nil)},
		{result: providerResult("note two", nil)},
		{err: fmt.Errorf("provider rate limit reached: %w (%w)",
			summarization.ErrRateLimited, summarization.ErrRetryable)},
	}}
	store := &fakeRunStore{}

	_, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), request)
	if !errors.Is(err, summarization.ErrRetryable) || errors.Is(err, summarization.ErrPermanent) {
		t.Errorf("Summarize() error = %v, want the provider failure classified as retryable", err)
	}
	if len(store.appended) != 2 {
		t.Errorf("appended sections = %d, want the two finished sections intact", len(store.appended))
	}
	if store.restarts != 0 {
		t.Errorf("restarts = %d, want the run left as it is", store.restarts)
	}
	if len(store.failedWith) != 0 {
		t.Errorf("recorded failures = %d, want the run left running for the resume", len(store.failedWith))
	}
	if store.run.Status != statusRunning {
		t.Errorf("run status = %q, want the run left running for the resume", store.run.Status)
	}
}

func TestSummarizeStopsOnPermanentFailureAndFailsTheRun(t *testing.T) {
	request := testRequest(
		chunk(1, page(1), strings.Repeat("a", 300)),
		chunk(2, page(2), strings.Repeat("b", 300)),
		chunk(3, page(3), strings.Repeat("c", 300)),
		chunk(4, page(4), strings.Repeat("d", 300)),
		chunk(5, page(5), strings.Repeat("e", 300)),
	)
	provider := &fakeProvider{script: []scriptedCall{
		{result: providerResult("note one", nil)},
		{err: fmt.Errorf("provider rejected the configured credentials: %w (%w)",
			summarization.ErrInvalidCredentials, summarization.ErrPermanent)},
	}}
	store := &fakeRunStore{}

	if _, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), request); err == nil {
		t.Fatal("Summarize() error = nil, want the attempt to stop on the provider failure")
	}
	if len(store.appended) != 1 {
		t.Errorf("appended sections = %d, want the finished section kept", len(store.appended))
	}
	if store.run.Status != "failed" {
		t.Errorf("run status = %q, want a permanent failure to settle the run", store.run.Status)
	}
	if len(store.failedWith) != 1 {
		t.Errorf("recorded failures = %d, want the permanent cause recorded", len(store.failedWith))
	}
}

func TestSummarizeAggregatesTokenUsageAcrossTheCallsOfTheAttempt(t *testing.T) {
	provider := &fakeProvider{script: []scriptedCall{
		{result: providerResult("note one", tokenCounts(10, 5, 15))},
		{result: providerResult("note two", nil)},
		{result: providerResult("note three", tokenCounts(7, 3, 10))},
		{result: providerResult(validSummaryJSON, tokenCounts(1, 1, 2))},
	}}
	store := &fakeRunStore{}

	result, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), testRequest(
		chunk(1, page(1), strings.Repeat("a", 300)),
		chunk(2, page(2), strings.Repeat("b", 300)),
		chunk(3, page(3), strings.Repeat("c", 300)),
		chunk(4, page(4), strings.Repeat("d", 300)),
		chunk(5, page(5), strings.Repeat("e", 300)),
	))
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}

	if !reflect.DeepEqual(result.InputTokens, tokenCount(18)) ||
		!reflect.DeepEqual(result.OutputTokens, tokenCount(9)) ||
		!reflect.DeepEqual(result.TotalTokens, tokenCount(27)) {
		t.Errorf("tokens = (%v, %v, %v), want (18, 9, 27)", result.InputTokens, result.OutputTokens, result.TotalTokens)
	}
}

func TestSummarizeLeavesTokenUsageUnknownWhenTheProviderReportsNone(t *testing.T) {
	provider := &fakeProvider{script: []scriptedCall{{result: providerResult(validSummaryJSON, nil)}}}
	store := &fakeRunStore{}

	result, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), testRequest(
		chunk(1, page(1), "one"),
		chunk(2, page(2), "two"),
	))
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if result.InputTokens != nil || result.OutputTokens != nil || result.TotalTokens != nil {
		t.Errorf("tokens = (%v, %v, %v), want all unknown",
			result.InputTokens, result.OutputTokens, result.TotalTokens)
	}
}

func TestSummarizeFailsContentBeyondTheMaximumSectionsWithoutAProviderCall(t *testing.T) {
	provider := &fakeProvider{}
	store := &fakeRunStore{}
	config := testConfig()
	config.MaxSections = 2

	_, err := newTestEngine(t, provider, store, config).Summarize(context.Background(), testRequest(
		chunk(1, page(1), strings.Repeat("a", 500)),
		chunk(2, page(2), strings.Repeat("b", 500)),
		chunk(3, page(3), strings.Repeat("c", 500)),
	))
	if !errors.Is(err, ErrTooManySections) {
		t.Errorf("Summarize() error = %v, want ErrTooManySections", err)
	}
	if len(provider.calls) != 0 {
		t.Errorf("provider calls = %d, want none", len(provider.calls))
	}
}

func TestSummarizeFailsAnOversizedChunkBeforeTheProviderCall(t *testing.T) {
	// The budget leaves 825 usable input tokens at one character per token, which a 2000-character chunk cannot fit on any path.
	for name, chunks := range map[string][]Chunk{
		"a lone oversized chunk": {chunk(1, page(1), strings.Repeat("x", 2000))},
		"an oversized chunk beside a small one": {
			chunk(1, page(1), strings.Repeat("x", 2000)),
			chunk(2, page(2), "small"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			provider := &fakeProvider{}
			store := &fakeRunStore{}

			result, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(), testRequest(chunks...))
			if !errors.Is(err, ErrInputOverBudget) {
				t.Errorf("Summarize() error = %v, want ErrInputOverBudget", err)
			}
			if !strings.Contains(err.Error(), "2000") {
				t.Errorf("Summarize() error = %v, want the token estimate of the oversized content named", err)
			}
			if len(provider.calls) != 0 {
				t.Errorf("provider calls = %d, want none before the budget guard", len(provider.calls))
			}
			if !reflect.DeepEqual(result, Result{}) {
				t.Errorf("result = %+v, want no summary persisted for content no call can carry", result)
			}
		})
	}
}

func TestSummarizeRunsContentThatFillsTheUsableInputBudget(t *testing.T) {
	// The budget leaves 825 usable input tokens at one character per token, so the boundary content travels whole and one character more fails pre-flight.
	fitting := strings.Repeat("x", 825)
	provider := &fakeProvider{script: []scriptedCall{{result: providerResult(validSummaryJSON, nil)}}}
	store := &fakeRunStore{}

	result, err := newTestEngine(t, provider, store, testConfig()).Summarize(context.Background(),
		testRequest(chunk(1, page(1), fitting)))
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if len(provider.calls) != 1 {
		t.Fatalf("provider calls = %d, want the single pass for content within budget", len(provider.calls))
	}
	assertPromptDelimitsText(t, provider.calls[0].UserPrompt, fitting)
	if !reflect.DeepEqual(result.Summary, wantSummary) {
		t.Errorf("Summary = %+v, want %+v", result.Summary, wantSummary)
	}

	beyond := &fakeProvider{}
	beyondResult, err := newTestEngine(t, beyond, &fakeRunStore{}, testConfig()).Summarize(context.Background(),
		testRequest(chunk(1, page(1), strings.Repeat("x", 826))))
	if !errors.Is(err, ErrInputOverBudget) {
		t.Errorf("Summarize() error = %v, want ErrInputOverBudget one token past the budget", err)
	}
	if len(beyond.calls) != 0 {
		t.Errorf("provider calls = %d, want none", len(beyond.calls))
	}
	if !reflect.DeepEqual(beyondResult, Result{}) {
		t.Errorf("result = %+v, want no summary persisted for content no call can carry", beyondResult)
	}
}

func TestContentFingerprintCoversTheOrderedChunkTexts(t *testing.T) {
	first := ContentFingerprint([]Chunk{chunk(1, nil, "one"), chunk(2, nil, "two")})
	again := ContentFingerprint([]Chunk{chunk(1, nil, "one"), chunk(2, nil, "two")})
	reordered := ContentFingerprint([]Chunk{chunk(1, nil, "two"), chunk(2, nil, "one")})
	changed := ContentFingerprint([]Chunk{chunk(1, nil, "one"), chunk(2, nil, "three")})

	if first != again {
		t.Errorf("fingerprint = %s, want the same digest for the same content", again)
	}
	if len(first) != 64 {
		t.Errorf("fingerprint length = %d, want the 64 characters of a SHA-256 hex digest", len(first))
	}
	if first == reordered {
		t.Error("fingerprint = equal for a reordered content, want a different digest")
	}
	if first == changed {
		t.Error("fingerprint = equal for changed content, want a different digest")
	}
}

func TestNewEngineRejectsInvalidDependenciesAndConfiguration(t *testing.T) {
	store := &fakeRunStore{}
	provider := &fakeProvider{}

	for name, tc := range map[string]struct {
		provider summarization.Provider
		runs     RunStore
		config   Config
	}{
		"no provider": {runs: store, config: testConfig()},
		"no run store": {provider: provider,
			config: testConfig()},
		"no input budget":  {provider: provider, runs: store, config: Config{MaxOutputTokens: 200}},
		"no output budget": {provider: provider, runs: store, config: Config{MaxInputTokens: 1000}},
		"no room for text": {provider: provider, runs: store, config: Config{
			MaxInputTokens:  1000,
			MaxOutputTokens: 200,
		}},
		"negative characters per token": {provider: provider, runs: store, config: func() Config {
			config := testConfig()
			config.CharactersPerToken = -1

			return config
		}()},
		"negative maximum sections": {provider: provider, runs: store, config: func() Config {
			config := testConfig()
			config.MaxSections = -1

			return config
		}()},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewEngine(tc.provider, tc.runs, tc.config); err == nil {
				t.Error("NewEngine() error = nil, want a rejection")
			}
		})
	}
}

func TestNewEngineAppliesTheNamedDefaults(t *testing.T) {
	engine, err := NewEngine(&fakeProvider{}, &fakeRunStore{}, Config{MaxInputTokens: 100000, MaxOutputTokens: 2048})
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}
	if engine.limits.charactersPerToken != DefaultCharactersPerToken {
		t.Errorf("characters per token = %d, want %d", engine.limits.charactersPerToken, DefaultCharactersPerToken)
	}
	if engine.maxSections != DefaultMaxSections {
		t.Errorf("maximum sections = %d, want %d", engine.maxSections, DefaultMaxSections)
	}
	if want := 100000 - DefaultSystemPromptTokens - DefaultOutputReserveTokens - DefaultSafetyMarginTokens; engine.limits.sectionInputTokens != want {
		t.Errorf("section input tokens = %d, want %d from the named reserves", engine.limits.sectionInputTokens, want)
	}
}

// testConfig bounds one attempt with one character per token, which keeps the budget arithmetic legible.
func testConfig() Config {
	return Config{
		MaxInputTokens:      1000,
		MaxOutputTokens:     200,
		CharactersPerToken:  1,
		SystemPromptTokens:  100,
		OutputReserveTokens: 50,
		SafetyMarginTokens:  25,
		SectionOutputTokens: 60,
		MaxSections:         4,
	}
}

// newTestEngine builds an engine over the fake collaborators, failing the test when the configuration is refused.
func newTestEngine(t *testing.T, provider summarization.Provider, runs RunStore, config Config) *Engine {
	t.Helper()

	engine, err := NewEngine(provider, runs, config)
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}

	return engine
}

// testRequest is the identity of one attempt, with chunks for its content.
func testRequest(chunks ...Chunk) Request {
	return Request{
		DocumentID:      uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		ProcessingJobID: uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		Attempt:         1,
		Chunks:          chunks,
	}
}

// chunk builds one chunk of text, numbered from one and naming its page when it has one.
func chunk(index int, page *int, text string) Chunk {
	return Chunk{Index: index, PageNumber: page, Text: text}
}

// page returns the page number of a chunk from a paged format.
func page(number int) *int {
	return &number
}

// pagedChunksOfLength builds one chunk per page, each holding the given number of characters.
func pagedChunksOfLength(length int, pages ...int) []Chunk {
	chunks := make([]Chunk, 0, len(pages))
	for position, number := range pages {
		chunks = append(chunks, chunk(position+1, page(number), strings.Repeat("x", length)))
	}

	return chunks
}

// sectionedProvider scripts one provider answer per section and one for the combination.
func sectionedProvider() *fakeProvider {
	return &fakeProvider{script: []scriptedCall{
		{result: providerResult("note one", nil)},
		{result: providerResult("note two", nil)},
		{result: providerResult("note three", nil)},
		{result: providerResult(validSummaryJSON, nil)},
	}}
}

// providerResult is one normalized provider answer.
func providerResult(text string, counts []*int32) summarization.Result {
	result := summarization.Result{Text: text, Model: "test-model"}
	if len(counts) == 3 {
		result.InputTokens, result.OutputTokens, result.TotalTokens = counts[0], counts[1], counts[2]
	}

	return result
}

// tokenCounts returns the token counts of one provider answer, where nil records a count the provider did not report.
func tokenCounts(values ...int32) []*int32 {
	if len(values) == 0 {
		return nil
	}

	counts := make([]*int32, 0, len(values))
	for _, value := range values {
		count := value
		counts = append(counts, &count)
	}

	return counts
}

// tokenCount returns the one pointer a token count travels in.
func tokenCount(value int32) *int32 {
	return &value
}

// sectionTexts joins the section texts, which is the content the sections carry between them.
func sectionTexts(sections []section) string {
	texts := make([]string, 0, len(sections))
	for _, current := range sections {
		texts = append(texts, current.text())
	}

	return strings.Join(texts, "\n\n")
}

// sectionIndices lists the chunk indices every section covers.
func sectionIndices(sections []section) [][]int32 {
	indices := make([][]int32, 0, len(sections))
	for _, current := range sections {
		indices = append(indices, current.chunkIndices())
	}

	return indices
}

// assertPromptDelimitsText reports whether a prompt wraps the text it carries in the untrusted-data markers, in that order.
func assertPromptDelimitsText(t *testing.T, prompt, text string) {
	t.Helper()

	start := strings.Index(prompt, contentStartMarker)
	end := strings.Index(prompt, contentEndMarker)
	if start < 0 || end < 0 || end < start {
		t.Fatalf("prompt delimiters = (%d, %d), want the start marker before the end marker", start, end)
	}
	if text != "" && !strings.Contains(prompt[start:end], text) {
		t.Errorf("prompt text = %q, want the delimited text to hold %q", prompt[start:end], text)
	}
}

// storedSection is one section summary a previous attempt stored.
func storedSection(index int, chunkIndices []int32, text string) summaries.SectionSummary {
	return summaries.SectionSummary{SectionIndex: index, SourceChunkIndices: chunkIndices, SummaryText: text}
}

// scriptedCall is one outcome the fake provider answers with.
type scriptedCall struct {
	result summarization.Result
	err    error
}

// fakeProvider answers the calls of one attempt from a script, recording every request it received.
type fakeProvider struct {
	script []scriptedCall
	calls  []summarization.Request
}

func (f *fakeProvider) Summarize(_ context.Context, request summarization.Request) (summarization.Result, error) {
	position := len(f.calls)
	f.calls = append(f.calls, request)
	if position >= len(f.script) {
		return summarization.Result{}, errors.New("fake provider: no scripted outcome left")
	}

	return f.script[position].result, f.script[position].err
}

// fakeRunStore mirrors the run repository rules the engine relies on: one run per processing job, contiguous section indices, and a settled run that accepts no appends.
type fakeRunStore struct {
	run        *summaries.Run
	sections   []summaries.SectionSummary
	appended   []summaries.AppendSectionParams
	failedWith []error
	restarts   int
}

func (s *fakeRunStore) CreateOrLoad(_ context.Context, params summaries.CreateRunParams) (*summaries.Run, error) {
	if s.run == nil {
		s.run = newFakeRun(params)
	}

	return s.run, nil
}

func (s *fakeRunStore) Sections(_ context.Context, runID uuid.UUID) ([]summaries.SectionSummary, error) {
	if s.run == nil || s.run.ID != runID {
		return nil, fmt.Errorf("load sections of summarization run %s: %w", runID, summaries.ErrRunNotFound)
	}

	stored := make([]summaries.SectionSummary, len(s.sections))
	copy(stored, s.sections)

	return stored, nil
}

func (s *fakeRunStore) AppendSection(
	_ context.Context,
	params summaries.AppendSectionParams,
) (*summaries.SectionSummary, error) {
	switch {
	case s.run == nil || params.RunID != s.run.ID:
		return nil, fmt.Errorf("append section %d: %w", params.SectionIndex, summaries.ErrRunNotFound)
	case s.run.Status != statusRunning:
		return nil, fmt.Errorf("append section %d to summarization run %s: %w",
			params.SectionIndex, params.RunID, summaries.ErrRunNotRunning)
	}

	nextIndex := 1
	if len(s.sections) > 0 {
		nextIndex = s.sections[len(s.sections)-1].SectionIndex + 1
	}
	if params.SectionIndex != nextIndex {
		return nil, fmt.Errorf("append section %d to summarization run %s: %w",
			params.SectionIndex, params.RunID, summaries.ErrSectionOutOfOrder)
	}

	section := summaries.SectionSummary{
		RunID:              params.RunID,
		SectionIndex:       params.SectionIndex,
		SourceChunkIndices: params.SourceChunkIndices,
		SummaryText:        params.SummaryText,
		InputTokens:        params.InputTokens,
		OutputTokens:       params.OutputTokens,
	}
	s.sections = append(s.sections, section)
	s.appended = append(s.appended, params)

	return &section, nil
}

func (s *fakeRunStore) Fail(_ context.Context, runID uuid.UUID, cause error) error {
	switch {
	case s.run == nil || s.run.ID != runID:
		return fmt.Errorf("fail summarization run %s: %w", runID, summaries.ErrRunNotFound)
	case s.run.Status != statusRunning:
		return fmt.Errorf("fail summarization run %s: %w", runID, summaries.ErrRunNotRunning)
	}

	s.run.Status = "failed"
	s.failedWith = append(s.failedWith, cause)

	return nil
}

func (s *fakeRunStore) Restart(_ context.Context, params summaries.CreateRunParams) (*summaries.Run, error) {
	s.sections = nil
	s.appended = nil
	s.run = newFakeRun(params)
	s.restarts++

	return s.run, nil
}

// newFakeRun is the stored run a job starts from.
func newFakeRun(params summaries.CreateRunParams) *summaries.Run {
	return &summaries.Run{
		ID:                 uuid.New(),
		DocumentID:         params.DocumentID,
		ProcessingJobID:    params.ProcessingJobID,
		Attempt:            params.Attempt,
		Status:             statusRunning,
		ContentFingerprint: params.ContentFingerprint,
	}
}

// seededRunStore is a store holding the run and sections a previous attempt left behind.
func seededRunStore(t *testing.T, fingerprint string, sections ...summaries.SectionSummary) *fakeRunStore {
	t.Helper()

	store := &fakeRunStore{}
	request := testRequest()
	run, err := store.CreateOrLoad(context.Background(), summaries.CreateRunParams{
		DocumentID:         request.DocumentID,
		ProcessingJobID:    request.ProcessingJobID,
		Attempt:            request.Attempt,
		ContentFingerprint: fingerprint,
	})
	if err != nil {
		t.Fatalf("CreateOrLoad() error = %v", err)
	}

	// The sections are seeded as stored rows, because a gap or a misaligned coverage is a state the repository itself would never append.
	for _, section := range sections {
		section.RunID = run.ID
		store.sections = append(store.sections, section)
	}

	return store
}
