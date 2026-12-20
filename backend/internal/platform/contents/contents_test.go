package contents

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDeriveResultNumbersChunksAndComputesCounts(t *testing.T) {
	result, err := deriveResult(SaveParams{
		Extractor: "pdf",
		Chunks: []ExtractedChunk{
			{PageNumber: pageNumber(1), Text: "page one"},
			{PageNumber: pageNumber(2), Text: ""},
			{PageNumber: pageNumber(3), Text: "page three"},
		},
	})
	if err != nil {
		t.Fatalf("deriveResult() error = %v", err)
	}

	if result.Extractor != "pdf" {
		t.Errorf("deriveResult() extractor = %q, want pdf", result.Extractor)
	}
	if result.PageCount != 3 {
		t.Errorf("deriveResult() page count = %d, want 3", result.PageCount)
	}
	if result.ChunkCount != 3 {
		t.Errorf("deriveResult() chunk count = %d, want 3", result.ChunkCount)
	}
	if result.CharacterCount != 18 {
		t.Errorf("deriveResult() character count = %d, want 18", result.CharacterCount)
	}

	want := []storedChunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "page one", CharacterCount: 8},
		{Index: 2, PageNumber: pageNumber(2), Text: "", CharacterCount: 0},
		{Index: 3, PageNumber: pageNumber(3), Text: "page three", CharacterCount: 10},
	}
	assertStoredChunks(t, result.Chunks, want)
}

func TestDeriveResultCountsCharactersNotBytes(t *testing.T) {
	result, err := deriveResult(SaveParams{
		Extractor: "txt",
		Chunks:    []ExtractedChunk{{Text: "héllo→"}},
	})
	if err != nil {
		t.Fatalf("deriveResult() error = %v", err)
	}

	if result.CharacterCount != 6 {
		t.Errorf("deriveResult() character count = %d, want 6 runes of the nine bytes it holds", result.CharacterCount)
	}
}

func TestDeriveResultReadsAPageLessFormatAsOnePage(t *testing.T) {
	result, err := deriveResult(SaveParams{
		Extractor: "txt",
		Chunks: []ExtractedChunk{
			{Text: "first chunk"},
			{Text: "second chunk"},
		},
	})
	if err != nil {
		t.Fatalf("deriveResult() error = %v", err)
	}

	if result.PageCount != 1 {
		t.Errorf("deriveResult() page count = %d, want 1 for a format without pages", result.PageCount)
	}
	if result.ChunkCount != 2 {
		t.Errorf("deriveResult() chunk count = %d, want 2", result.ChunkCount)
	}
	if result.CharacterCount != 23 {
		t.Errorf("deriveResult() character count = %d, want 23", result.CharacterCount)
	}
	want := []storedChunk{
		{Index: 1, PageNumber: nil, Text: "first chunk", CharacterCount: 11},
		{Index: 2, PageNumber: nil, Text: "second chunk", CharacterCount: 12},
	}
	assertStoredChunks(t, result.Chunks, want)
}

func TestDeriveResultKeepsAResultWithoutChunks(t *testing.T) {
	result, err := deriveResult(SaveParams{Extractor: "pdf"})
	if err != nil {
		t.Fatalf("deriveResult() error = %v", err)
	}

	if result.PageCount != 1 {
		t.Errorf("deriveResult() page count = %d, want 1, the only count a text-free result can hold", result.PageCount)
	}
	if result.ChunkCount != 0 || result.CharacterCount != 0 {
		t.Errorf("deriveResult() counts = (chunks %d, characters %d), want (0, 0)", result.ChunkCount, result.CharacterCount)
	}
	if len(result.Chunks) != 0 {
		t.Errorf("deriveResult() chunks = %d, want none", len(result.Chunks))
	}
}

func TestDeriveResultRejectsValuesTheColumnsCannotHold(t *testing.T) {
	cases := []struct {
		name   string
		params SaveParams
	}{
		{
			name:   "no extractor",
			params: SaveParams{Chunks: []ExtractedChunk{{Text: "page one"}}},
		},
		{
			name: "extractor past the column limit",
			params: SaveParams{
				Extractor: strings.Repeat("a", maxExtractorLength+1),
				Chunks:    []ExtractedChunk{{Text: "page one"}},
			},
		},
		{
			name: "page number of zero",
			params: SaveParams{
				Extractor: "pdf",
				Chunks:    []ExtractedChunk{{PageNumber: pageNumber(0), Text: "page one"}},
			},
		},
		{
			name: "negative page number",
			params: SaveParams{
				Extractor: "pdf",
				Chunks:    []ExtractedChunk{{PageNumber: pageNumber(-1), Text: "page one"}},
			},
		},
		{
			name: "page number past the column limit",
			params: SaveParams{
				Extractor: "pdf",
				Chunks:    []ExtractedChunk{{PageNumber: pageNumber(maximumPageNumber + 1), Text: "page one"}},
			},
		},
	}
	for _, testCase := range cases {
		if _, err := deriveResult(testCase.params); err == nil {
			t.Errorf("deriveResult() with %s error = nil, want a rejection", testCase.name)
		}
	}
}

func TestDeriveResultAcceptsTheLargestPageNumberTheColumnHolds(t *testing.T) {
	result, err := deriveResult(SaveParams{
		Extractor: "pdf",
		Chunks:    []ExtractedChunk{{PageNumber: pageNumber(maximumPageNumber), Text: "last page"}},
	})
	if err != nil {
		t.Fatalf("deriveResult() error = %v", err)
	}

	if result.PageCount != maximumPageNumber {
		t.Errorf("deriveResult() page count = %d, want %d", result.PageCount, maximumPageNumber)
	}
}

func TestChunkRowMapsAStoredChunk(t *testing.T) {
	index, characters := 2, 7
	page := 3
	text := "chunk text"
	createdAt := time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)
	var row resultRow
	row.chunkID = &uuid.UUID{}
	row.chunkIndex = &index
	row.chunkPageNumber = &page
	row.chunkText = &text
	row.chunkCharacterCount = &characters
	row.chunkCreatedAt = &createdAt

	chunk := row.chunk()
	if chunk == nil {
		t.Fatal("chunk() = nil, want the stored chunk of the row")
	}
	if chunk.Index != index {
		t.Errorf("chunk() index = %d, want %d", chunk.Index, index)
	}
	if chunk.PageNumber == nil || *chunk.PageNumber != page {
		t.Errorf("chunk() page number = %v, want %d", chunk.PageNumber, page)
	}
	if chunk.Text != text {
		t.Errorf("chunk() text = %q, want %q", chunk.Text, text)
	}
	if chunk.CharacterCount != characters {
		t.Errorf("chunk() character count = %d, want %d", chunk.CharacterCount, characters)
	}
	if !chunk.CreatedAt.Equal(createdAt) {
		t.Errorf("chunk() created at = %v, want %v", chunk.CreatedAt, createdAt)
	}
}

func TestChunkRowReportsNoChunkWhenTheJoinFoundNone(t *testing.T) {
	if chunk := (resultRow{}).chunk(); chunk != nil {
		t.Errorf("chunk() = %+v, want nil for a result without chunks", chunk)
	}
}

func TestNewRepositoryRejectsAMissingPool(t *testing.T) {
	if _, err := NewRepository(nil); err == nil {
		t.Error("NewRepository() error = nil, want a rejection")
	}
}

func TestRepositoryGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	repository := &Repository{}

	if err := repository.Save(context.Background(), uuid.Nil, uuid.New(), SaveParams{Extractor: "pdf"}); err == nil || errors.Is(err, ErrDocumentNotFound) || !strings.Contains(err.Error(), "user id is required") {
		t.Errorf("Save() without a user id error = %v, want the missing user id reported as a validation error, not a missing document", err)
	}
	if err := repository.Save(context.Background(), uuid.New(), uuid.Nil, SaveParams{Extractor: "pdf"}); !errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("Save() without a document id error = %v, want contents.ErrDocumentNotFound", err)
	}
	if _, err := repository.Read(context.Background(), uuid.New(), uuid.Nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read() without a document id error = %v, want contents.ErrNotFound", err)
	}
}

func TestSaveInTxRejectsAMissingTransactionBeforeItQueries(t *testing.T) {
	repository := &Repository{}

	if err := repository.SaveInTx(context.Background(), nil, uuid.New(), uuid.New(), SaveParams{Extractor: "pdf"}); err == nil || errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("SaveInTx() without a transaction error = %v, want a missing transaction rejection", err)
	}
	if err := repository.SaveInTx(context.Background(), nil, uuid.Nil, uuid.New(), SaveParams{Extractor: "pdf"}); err == nil || !strings.Contains(err.Error(), "user id is required") {
		t.Errorf("SaveInTx() without a user id error = %v, want the missing user id rejection", err)
	}
	if err := repository.SaveInTx(context.Background(), nil, uuid.New(), uuid.Nil, SaveParams{Extractor: "pdf"}); !errors.Is(err, ErrDocumentNotFound) {
		t.Errorf("SaveInTx() without a document id error = %v, want contents.ErrDocumentNotFound", err)
	}
}

func pageNumber(page int) *int {
	return &page
}

func assertStoredChunks(t *testing.T, got []storedChunk, want []storedChunk) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("chunks = %d, want %d", len(got), len(want))
	}
	for i, wantChunk := range want {
		if got[i].Index != wantChunk.Index || got[i].Text != wantChunk.Text || got[i].CharacterCount != wantChunk.CharacterCount {
			t.Errorf("chunk at position %d = %+v, want index %d, text %q, %d characters",
				i, got[i], wantChunk.Index, wantChunk.Text, wantChunk.CharacterCount)
		}
		switch {
		case wantChunk.PageNumber == nil && got[i].PageNumber != nil:
			t.Errorf("chunk at position %d page number = %d, want none", i, *got[i].PageNumber)
		case wantChunk.PageNumber != nil && got[i].PageNumber == nil:
			t.Errorf("chunk at position %d page number = none, want %d", i, *wantChunk.PageNumber)
		case wantChunk.PageNumber != nil && *got[i].PageNumber != *wantChunk.PageNumber:
			t.Errorf("chunk at position %d page number = %d, want %d", i, *got[i].PageNumber, *wantChunk.PageNumber)
		}
	}
}
