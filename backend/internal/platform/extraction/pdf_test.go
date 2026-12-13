package extraction

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func TestPDFExtractsOneChunkPerPageInOrder(t *testing.T) {
	document := pdfDocument(t, twoPageDocument, "")

	result := extractFixture(t, NewPDFExtractor(), document, Limits{})

	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "\nPage one alpha", CharacterCount: 15},
		{Index: 2, PageNumber: pageNumber(2), Text: "\nPage two beta", CharacterCount: 14},
	}
	assertChunks(t, result.Chunks, want)
}

func TestPDFCountsCharactersAsRunes(t *testing.T) {
	// The WinAnsi byte 0xE9 decodes to one character of two UTF-8 bytes, which the chunk text holds with the newline the BT operator emits.
	document := pdfDocument(t, [][]byte{textStream("H\xe9llo")}, "")

	result := extractFixture(t, NewPDFExtractor(), document, Limits{})

	want := []Chunk{{Index: 1, PageNumber: pageNumber(1), Text: "\nH\u00e9llo", CharacterCount: 6}}
	assertChunks(t, result.Chunks, want)
	if size := len([]byte(result.Chunks[0].Text)); size != 7 {
		t.Errorf("chunk text holds %d bytes, want 7, which is what separates a rune count from a byte count", size)
	}
}

func TestPDFExtractsATextFreePageAsEmptyText(t *testing.T) {
	document := pdfDocument(t, [][]byte{graphicsStream(), graphicsStream()}, "")

	result := extractFixture(t, NewPDFExtractor(), document, Limits{})

	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "", CharacterCount: 0},
		{Index: 2, PageNumber: pageNumber(2), Text: "", CharacterCount: 0},
	}
	assertChunks(t, result.Chunks, want)
}

func TestPDFExtractsAPageWithoutAContentStream(t *testing.T) {
	document := pdfDocument(t, [][]byte{nil}, "")

	result := extractFixture(t, NewPDFExtractor(), document, Limits{})

	want := []Chunk{{Index: 1, PageNumber: pageNumber(1), Text: "", CharacterCount: 0}}
	assertChunks(t, result.Chunks, want)
}

func TestPDFRejectsADocumentThatDeclaresNoPages(t *testing.T) {
	// The page tree must resolve at least one page, so a document that declares none yields no chunks and cannot succeed.
	document := pdfDocument(t, nil, "")

	err := extractFixtureFailure(t, NewPDFExtractor(), document, Limits{})
	if !errors.Is(err, ErrMalformed) {
		t.Errorf("Extract() error = %v, want extraction.ErrMalformed", err)
	}
}

func TestPDFRejectsMalformedDocuments(t *testing.T) {
	document := pdfDocument(t, twoPageDocument, "")
	cases := map[string][]byte{
		"bytes without a PDF header": []byte("this is not a PDF, only words that go on and on"),
		"an empty file":              {},
		"a header without a trailer": []byte("%PDF-1.7\n<< /Type /Catalog >>\n%%EOF\n"),
		"a truncated document":       document[:len(document)/2],
		"a document with a broken cross-reference offset": func() []byte {
			patched := bytes.Clone(document)
			index := bytes.Index(patched, []byte("startxref"))
			copy(patched[index:], []byte("startxref\n999999\n%%EOF\n"))

			return patched
		}(),
	}

	for name, malformed := range cases {
		t.Run(name, func(t *testing.T) {
			err := extractFixtureFailure(t, NewPDFExtractor(), malformed, Limits{})

			if !errors.Is(err, ErrMalformed) {
				t.Errorf("Extract() error = %v, want extraction.ErrMalformed", err)
			}
		})
	}
}

func TestPDFRejectsDocumentsPastTheSizeLimit(t *testing.T) {
	document := pdfDocument(t, twoPageDocument, "")

	err := extractFixtureFailure(t, NewPDFExtractor(), document, Limits{MaxBytes: 32})
	if !errors.Is(err, ErrSizeExceeded) {
		t.Errorf("Extract() error = %v, want extraction.ErrSizeExceeded", err)
	}

	// A valid document one byte past the limit is rejected on its size, so the limit bites before any parsing.
	err = extractFixtureFailure(t, NewPDFExtractor(), document, Limits{MaxBytes: int64(len(document)) - 1})
	if !errors.Is(err, ErrSizeExceeded) {
		t.Errorf("Extract() error = %v, want extraction.ErrSizeExceeded", err)
	}
	if errors.Is(err, ErrMalformed) {
		t.Errorf("Extract() error = %v, want the size limit to reject before the document is parsed", err)
	}

	result := extractFixture(t, NewPDFExtractor(), document, Limits{MaxBytes: int64(len(document))})
	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "\nPage one alpha", CharacterCount: 15},
		{Index: 2, PageNumber: pageNumber(2), Text: "\nPage two beta", CharacterCount: 14},
	}
	assertChunks(t, result.Chunks, want)
}

func TestPDFRejectsDocumentsPastThePageLimit(t *testing.T) {
	document := pdfDocument(t, twoPageDocument, "")

	err := extractFixtureFailure(t, NewPDFExtractor(), document, Limits{MaxPages: 1})
	if !errors.Is(err, ErrPageLimitExceeded) {
		t.Errorf("Extract() error = %v, want extraction.ErrPageLimitExceeded", err)
	}

	result := extractFixture(t, NewPDFExtractor(), document, Limits{MaxPages: 2})
	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "\nPage one alpha", CharacterCount: 15},
		{Index: 2, PageNumber: pageNumber(2), Text: "\nPage two beta", CharacterCount: 14},
	}
	assertChunks(t, result.Chunks, want)

	// A limit that is not positive leaves the bound unrestricted.
	result = extractFixture(t, NewPDFExtractor(), document, Limits{})
	if len(result.Chunks) != 2 {
		t.Errorf("Extract() returned %d chunks without a page limit, want 2", len(result.Chunks))
	}
}

func TestPDFHonoursTheContextDeadline(t *testing.T) {
	document := pdfDocument(t, twoPageDocument, "")

	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
	defer cancelExpired()
	if _, err := NewPDFExtractor().Extract(expired, bytes.NewReader(document), int64(len(document)), Limits{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Extract() with an expired context error = %v, want context.DeadlineExceeded", err)
	}

	cancelled, cancelCancelled := context.WithCancel(context.Background())
	cancelCancelled()
	if _, err := NewPDFExtractor().Extract(cancelled, bytes.NewReader(document), int64(len(document)), Limits{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Extract() with a cancelled context error = %v, want context.Canceled", err)
	}

	result := extractFixture(t, NewPDFExtractor(), document, Limits{})
	if len(result.Chunks) != 2 {
		t.Errorf("Extract() with a live context returned %d chunks, want 2", len(result.Chunks))
	}
}

func TestPDFRejectsEncryptedDocuments(t *testing.T) {
	// A user password the library cannot guess fails while the document opens.
	passwordProtected := encryptedPDF(t, "secret")
	err := extractFixtureFailure(t, NewPDFExtractor(), passwordProtected, Limits{})
	if !errors.Is(err, ErrEncrypted) {
		t.Errorf("Extract() error = %v, want extraction.ErrEncrypted", err)
	}

	// An empty user password opens, so the encryption dictionary is what rejects the document.
	emptyPassword := encryptedPDF(t, "")
	err = extractFixtureFailure(t, NewPDFExtractor(), emptyPassword, Limits{})
	if !errors.Is(err, ErrEncrypted) {
		t.Errorf("Extract() error = %v, want extraction.ErrEncrypted", err)
	}
}

func TestPDFReportsAnEncryptionDictionaryItCannotOpenAsEncrypted(t *testing.T) {
	// The library reports an encryption dictionary it cannot open without a sentinel, so the error text is what keeps these documents classified as encrypted.
	cases := map[string][]byte{
		"an unsupported encryption filter": encryptedPDFWithDictionary(t, "<< /Filter /CustomCrypt /V 5 /R 5 /Length 128 >>"),
		"a missing trailer ID":             encryptedPDFWithDictionary(t, "<< /Filter /Standard /V 1 /R 2 /Length 40 >>"),
	}

	for name, document := range cases {
		t.Run(name, func(t *testing.T) {
			err := extractFixtureFailure(t, NewPDFExtractor(), document, Limits{})

			if !errors.Is(err, ErrEncrypted) {
				t.Errorf("Extract() error = %v, want extraction.ErrEncrypted", err)
			}
		})
	}
}

func TestPDFBoundsAnInflatedDeclaredPageCount(t *testing.T) {
	// The library reads the declared /Count without checking the page tree, so a document claiming two billion pages must not size the work by the claim.
	document := inflatedCountDocument(t, twoPageDocument, 2000000000)

	result := extractFixture(t, NewPDFExtractor(), document, Limits{})

	want := []Chunk{
		{Index: 1, PageNumber: pageNumber(1), Text: "\nPage one alpha", CharacterCount: 15},
		{Index: 2, PageNumber: pageNumber(2), Text: "\nPage two beta", CharacterCount: 14},
	}
	assertChunks(t, result.Chunks, want)
	// Sizing the slice by the declared count asks the runtime for tens of gigabytes, a fatal error that no recover catches.
	if capacity := cap(result.Chunks); capacity > initialChunkCapacity {
		t.Errorf("Extract() began with room for %d chunks, want no more than the %d it starts with", capacity, initialChunkCapacity)
	}

	// The page limit still rejects the claim before any chunk is allocated.
	err := extractFixtureFailure(t, NewPDFExtractor(), document, Limits{MaxPages: 1})
	if !errors.Is(err, ErrPageLimitExceeded) {
		t.Errorf("Extract() error = %v, want extraction.ErrPageLimitExceeded", err)
	}
}

func TestPDFRejectsADeclaredPageCountThatResolvesNoPages(t *testing.T) {
	// The library reads the declared /Count without checking the page tree, so a negative count must not read as an empty extraction instead of malformed structure.
	document := documentWithPageCount(t, twoPageDocument, -1, "")

	err := extractFixtureFailure(t, NewPDFExtractor(), document, Limits{})
	if !errors.Is(err, ErrMalformed) {
		t.Errorf("Extract() error = %v, want extraction.ErrMalformed", err)
	}

	// A text-free page still resolves one page, so the deliberate empty extraction survives while the declared count does not.
	result := extractFixture(t, NewPDFExtractor(), pdfDocument(t, [][]byte{graphicsStream()}, ""), Limits{})
	want := []Chunk{{Index: 1, PageNumber: pageNumber(1), Text: "", CharacterCount: 0}}
	assertChunks(t, result.Chunks, want)
}

func TestPDFRejectsArgumentsItCannotExtractWith(t *testing.T) {
	if _, err := NewPDFExtractor().Extract(context.Background(), nil, 64, Limits{}); err == nil {
		t.Error("Extract() without a reader error = nil, want the missing reader reported")
	}
	if _, err := NewPDFExtractor().Extract(context.Background(), bytes.NewReader(nil), -1, Limits{}); err == nil {
		t.Error("Extract() with a negative size error = nil, want the impossible size reported")
	}
}

func TestPDFExtractorReadsThePDFExtension(t *testing.T) {
	if format := NewPDFExtractor().Format(); format != ".pdf" {
		t.Errorf("Format() = %q, want \".pdf\"", format)
	}
}

// extractFixture reads the document through the extractor with the exact byte length a stored object reports, failing the test when the extraction errors.
func extractFixture(t *testing.T, extractor Extractor, document []byte, limits Limits) Result {
	t.Helper()

	result, err := extractor.Extract(context.Background(), bytes.NewReader(document), int64(len(document)), limits)
	if err != nil {
		t.Fatalf("Extract() error = %v", err)
	}

	return result
}

// extractFixtureFailure reads the document expecting the failure a caller classifies, and returns it.
func extractFixtureFailure(t *testing.T, extractor Extractor, document []byte, limits Limits) error {
	t.Helper()

	result, err := extractor.Extract(context.Background(), bytes.NewReader(document), int64(len(document)), limits)
	if err == nil {
		t.Fatalf("Extract() error = nil, want a failure")
	}
	if result.Chunks != nil {
		t.Errorf("Extract() chunks = %v, want none alongside the failure", result.Chunks)
	}

	return err
}
