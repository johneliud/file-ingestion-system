package summaries

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
)

func TestNormalizeTrimsDropsBlanksAndDeduplicatesInOrder(t *testing.T) {
	normalized, err := StructuredSummary{
		Overview:          "  quarterly overview  ",
		KeyPoints:         []string{" revenue grew ", "", "revenue grew", "costs fell", "   ", "costs fell"},
		ImportantFindings: []string{" finding one ", "finding one"},
		Conclusions:       []string{" conclusion "},
		NotableDetails:    []string{},
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}

	want := StructuredSummary{
		Overview:          "quarterly overview",
		KeyPoints:         []string{"revenue grew", "costs fell"},
		ImportantFindings: []string{"finding one"},
		Conclusions:       []string{"conclusion"},
		NotableDetails:    []string{},
	}
	if !reflect.DeepEqual(normalized, want) {
		t.Errorf("Normalize() = %+v, want %+v", normalized, want)
	}
}

func TestNormalizeKeepsArraysPresentWhenEveryEntryIsBlank(t *testing.T) {
	normalized, err := StructuredSummary{
		Overview:          "overview",
		KeyPoints:         []string{"", "  "},
		ImportantFindings: []string{},
		Conclusions:       []string{"  "},
		NotableDetails:    []string{},
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}

	for name, entries := range map[string][]string{
		"key_points":         normalized.KeyPoints,
		"important_findings": normalized.ImportantFindings,
		"conclusions":        normalized.Conclusions,
		"notable_details":    normalized.NotableDetails,
	} {
		if entries == nil {
			t.Errorf("normalized %s = nil, want a present empty array", name)
		}
	}

	encoded, err := json.Marshal(normalized)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	for _, field := range []string{"key_points", "important_findings", "conclusions", "notable_details"} {
		if !strings.Contains(string(encoded), `"`+field+`":[]`) {
			t.Errorf("encoded summary = %s, want %s present as an empty array", encoded, field)
		}
	}
}

func TestNormalizeRejectsInvalidSummaries(t *testing.T) {
	valid := validSummary()
	cases := []struct {
		name   string
		mutate func(*StructuredSummary)
	}{
		{name: "empty overview", mutate: func(s *StructuredSummary) { s.Overview = "" }},
		{name: "blank overview", mutate: func(s *StructuredSummary) { s.Overview = "  \t " }},
		{name: "nil key points", mutate: func(s *StructuredSummary) { s.KeyPoints = nil }},
		{name: "nil important findings", mutate: func(s *StructuredSummary) { s.ImportantFindings = nil }},
		{name: "nil conclusions", mutate: func(s *StructuredSummary) { s.Conclusions = nil }},
		{name: "nil notable details", mutate: func(s *StructuredSummary) { s.NotableDetails = nil }},
		{name: "too many key points", mutate: func(s *StructuredSummary) { s.KeyPoints = numberedEntries(maxEntriesPerField + 1) }},
	}
	for _, testCase := range cases {
		summary := valid
		testCase.mutate(&summary)
		if _, err := summary.Normalize(); err == nil {
			t.Errorf("Normalize() with %s error = nil, want a rejection", testCase.name)
		}
	}
}

func TestNormalizeCountsTheLimitAfterDeduplication(t *testing.T) {
	summary := validSummary()
	// Duplicates do not count toward the limit, because normalization removes them before the bound applies.
	summary.KeyPoints = append(numberedEntries(maxEntriesPerField), numberedEntries(maxEntriesPerField)...)

	normalized, err := summary.Normalize()
	if err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	if len(normalized.KeyPoints) != maxEntriesPerField {
		t.Errorf("normalized key points = %d, want %d", len(normalized.KeyPoints), maxEntriesPerField)
	}
}

func TestValidateSaveParamsRejectsInvalidResults(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*SaveParams)
	}{
		{name: "failed status", mutate: func(p *SaveParams) { p.Status = "failed" }},
		{name: "running status", mutate: func(p *SaveParams) { p.Status = "running" }},
		{name: "empty status", mutate: func(p *SaveParams) { p.Status = "" }},
		{name: "blank overview", mutate: func(p *SaveParams) { p.Summary.Overview = " " }},
		{name: "nil key points", mutate: func(p *SaveParams) { p.Summary.KeyPoints = nil }},
		{name: "no provider", mutate: func(p *SaveParams) { p.Provider = "  " }},
		{name: "provider past the column limit", mutate: func(p *SaveParams) { p.Provider = strings.Repeat("a", maxProviderLength+1) }},
		{name: "multibyte provider past the column limit", mutate: func(p *SaveParams) { p.Provider = strings.Repeat("é", maxProviderLength+1) }},
		{name: "no model", mutate: func(p *SaveParams) { p.Model = "" }},
		{name: "model past the column limit", mutate: func(p *SaveParams) { p.Model = strings.Repeat("a", maxModelLength+1) }},
		{name: "multibyte model past the column limit", mutate: func(p *SaveParams) { p.Model = strings.Repeat("→", maxModelLength+1) }},
		{name: "negative input tokens", mutate: func(p *SaveParams) { p.InputTokens = int32Pointer(-1) }},
		{name: "negative output tokens", mutate: func(p *SaveParams) { p.OutputTokens = int32Pointer(-1) }},
		{name: "negative total tokens", mutate: func(p *SaveParams) { p.TotalTokens = int32Pointer(-1) }},
		{name: "negative duration", mutate: func(p *SaveParams) { p.GenerationDurationMs = -1 }},
	}
	for _, testCase := range cases {
		params := validSaveParams()
		testCase.mutate(&params)
		if _, err := validateSaveParams(params); err == nil {
			t.Errorf("validateSaveParams() with %s error = nil, want a rejection", testCase.name)
		}
	}
}

func TestValidateSaveParamsNormalizesTheSummaryAndTrimsProviderAndModel(t *testing.T) {
	params := validSaveParams()
	params.Provider = " openrouter "
	params.Model = " test-model "
	params.Summary.KeyPoints = []string{" point ", "point", ""}

	validated, err := validateSaveParams(params)
	if err != nil {
		t.Fatalf("validateSaveParams() error = %v", err)
	}
	if validated.Provider != "openrouter" || validated.Model != "test-model" {
		t.Errorf("validated provider and model = (%q, %q), want (openrouter, test-model)", validated.Provider, validated.Model)
	}
	if !reflect.DeepEqual(validated.Summary.KeyPoints, []string{"point"}) {
		t.Errorf("validated key points = %v, want [point]", validated.Summary.KeyPoints)
	}
}

func TestValidateSaveParamsAcceptsMultibyteValuesAtTheColumnLimits(t *testing.T) {
	params := validSaveParams()
	// Each value holds more bytes than its limit but no more runes, so only a rune count accepts it.
	params.Provider = strings.Repeat("é", maxProviderLength)
	params.Model = strings.Repeat("→", maxModelLength)

	validated, err := validateSaveParams(params)
	if err != nil {
		t.Fatalf("validateSaveParams() error = %v", err)
	}
	if utf8.RuneCountInString(validated.Provider) != maxProviderLength {
		t.Errorf("validated provider runes = %d, want %d", utf8.RuneCountInString(validated.Provider), maxProviderLength)
	}
	if utf8.RuneCountInString(validated.Model) != maxModelLength {
		t.Errorf("validated model runes = %d, want %d", utf8.RuneCountInString(validated.Model), maxModelLength)
	}
}

func TestNewRepositoryRejectsAMissingPool(t *testing.T) {
	if _, err := NewRepository(nil); err == nil {
		t.Error("NewRepository() error = nil, want a rejection")
	}
}

func TestRepositoryGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	// The empty pool field proves the guards and validation answer before any statement is issued.
	repository := &Repository{}
	userID, documentID := uuid.New(), uuid.New()

	if err := repository.Save(context.Background(), uuid.Nil, documentID, validSaveParams()); err == nil || errors.Is(err, ErrDocumentNotFound) || !strings.Contains(err.Error(), "user id is required") {
		t.Errorf("Save() without a user id error = %v, want the missing user id reported as a validation error, not a missing document", err)
	}
	if err := repository.Save(context.Background(), userID, uuid.Nil, validSaveParams()); !errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("Save() without a document id error = %v, want summaries.ErrDocumentNotFound", err)
	}

	failed := validSaveParams()
	failed.Status = "failed"
	if err := repository.Save(context.Background(), userID, documentID, failed); err == nil || errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("Save() with a failed status error = %v, want a validation rejection before any query", err)
	}

	blank := validSaveParams()
	blank.Summary.Overview = " "
	if err := repository.Save(context.Background(), userID, documentID, blank); err == nil || errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("Save() with a blank overview error = %v, want a validation rejection before any query", err)
	}

	if _, err := repository.Read(context.Background(), userID, uuid.Nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read() without a document id error = %v, want summaries.ErrNotFound", err)
	}
}

// validSummary returns a summary holding one entry in every field.
func validSummary() StructuredSummary {
	return StructuredSummary{
		Overview:          "overview",
		KeyPoints:         []string{"key point"},
		ImportantFindings: []string{"important finding"},
		Conclusions:       []string{"conclusion"},
		NotableDetails:    []string{"notable detail"},
	}
}

// validSaveParams returns a completed save the columns can hold.
func validSaveParams() SaveParams {
	return SaveParams{
		Summary:              validSummary(),
		Provider:             "openrouter",
		Model:                "test-model",
		InputTokens:          int32Pointer(100),
		OutputTokens:         int32Pointer(25),
		TotalTokens:          int32Pointer(125),
		GenerationDurationMs: 1500,
		Status:               StatusCompleted,
	}
}

// numberedEntries returns distinct entries entry-1 through entry-count.
func numberedEntries(count int) []string {
	entries := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		entries = append(entries, fmt.Sprintf("entry-%d", i))
	}

	return entries
}

// int32Pointer returns the token count the way a provider reports it.
func int32Pointer(value int32) *int32 {
	return &value
}
