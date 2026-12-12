package extraction

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func TestEngineExtractsARegisteredFormat(t *testing.T) {
	document := pdfDocument(t, twoPageDocument, "")
	engine, err := NewEngine(NewPDFExtractor())
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}

	result, err := engine.Extract(context.Background(), ".pdf", bytes.NewReader(document), int64(len(document)), Limits{})
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}

	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "\nPage one alpha", CharacterCount: 15},
		{Index: 2, PageNumber: pageNumber(2), Text: "\nPage two beta", CharacterCount: 14},
	}
	assertChunks(t, result.Chunks, want)
}

func TestEngineReportsAnUnknownFormat(t *testing.T) {
	engine, err := NewEngine(NewPDFExtractor())
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}

	for _, extension := range []string{"", ".txt", ".docx"} {
		_, err := engine.Extract(context.Background(), extension, bytes.NewReader(nil), 0, Limits{})
		if !errors.Is(err, ErrUnsupportedFormat) {
			t.Errorf("Extract(%q) error = %v, want extraction.ErrUnsupportedFormat", extension, err)
		}
	}
}

func TestEnginePlugsInAnotherFormatWithoutChanging(t *testing.T) {
	plainText := stubExtractor{format: ".txt", chunks: []Chunk{{Index: 1, Text: "plain line", CharacterCount: 10}}}
	engine, err := NewEngine(NewPDFExtractor(), plainText)
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}

	result, err := engine.Extract(context.Background(), ".txt", bytes.NewReader(nil), 0, Limits{})
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}

	want := []Chunk{{Index: 1, Text: "plain line", CharacterCount: 10}}
	assertChunks(t, result.Chunks, want)
}

func TestEngineRefusesTwoExtractorsForOneFormat(t *testing.T) {
	if _, err := NewEngine(NewPDFExtractor(), NewPDFExtractor()); err == nil {
		t.Error("NewEngine() error = nil, want two extractors for one format refused")
	}
}

// stubExtractor stands in for a format that is not PDF, proving a later adapter plugs in without the engine changing.
type stubExtractor struct {
	format string
	chunks []Chunk
}

func (s stubExtractor) Format() string {
	return s.format
}

func (s stubExtractor) Extract(context.Context, io.ReaderAt, int64, Limits) (Result, error) {
	return Result{Chunks: s.chunks}, nil
}

// pageNumber returns the page number of a paged format, the way an extractor reports one.
func pageNumber(page int) *int {
	return &page
}

// assertChunks compares the extracted chunks in order, including the page numbers they carry.
func assertChunks(t *testing.T, got []Chunk, want []Chunk) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("chunks = %d, want %d", len(got), len(want))
	}
	for position, wantChunk := range want {
		if got[position].Index != wantChunk.Index {
			t.Errorf("chunk at position %d index = %d, want %d", position, got[position].Index, wantChunk.Index)
		}
		if got[position].Text != wantChunk.Text {
			t.Errorf("chunk at position %d text = %q, want %q", position, got[position].Text, wantChunk.Text)
		}
		if got[position].CharacterCount != wantChunk.CharacterCount {
			t.Errorf("chunk at position %d character count = %d, want %d", position, got[position].CharacterCount, wantChunk.CharacterCount)
		}
		switch {
		case wantChunk.PageNumber == nil && got[position].PageNumber != nil:
			t.Errorf("chunk at position %d page number = %d, want none", position, *got[position].PageNumber)
		case wantChunk.PageNumber != nil && got[position].PageNumber == nil:
			t.Errorf("chunk at position %d page number = none, want %d", position, *wantChunk.PageNumber)
		case wantChunk.PageNumber != nil && *got[position].PageNumber != *wantChunk.PageNumber:
			t.Errorf("chunk at position %d page number = %d, want %d", position, *got[position].PageNumber, *wantChunk.PageNumber)
		}
	}
}
