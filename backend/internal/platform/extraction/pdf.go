package extraction

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/johneliud/file-ingestion-system/backend/internal/validation"
	"github.com/ledongthuc/pdf"
)

// initialChunkCapacity is the room the chunk slice starts with, because the declared page count is untrusted and append grows the slice from there.
const initialChunkCapacity = 8

// PDFExtractor reads text out of a PDF one page at a time.
type PDFExtractor struct{}

// NewPDFExtractor builds the PDF extraction adapter.
func NewPDFExtractor() PDFExtractor {
	return PDFExtractor{}
}

// Format reports that the adapter reads .pdf documents.
func (e PDFExtractor) Format() string {
	return validation.ExtensionPDF
}

// Extract pulls one chunk per page in page order; the pdf library panics on malformed objects instead of returning an error, so a recovered panic is classified like any other parse failure.
func (e PDFExtractor) Extract(ctx context.Context, reader io.ReaderAt, size int64, limits Limits) (result Result, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result = Result{}
			err = fmt.Errorf("extract pdf: %w: %v", ErrMalformed, recovered)
		}
	}()

	if reader == nil {
		return Result{}, errors.New("extract pdf: reader is required")
	}
	if size < 0 {
		return Result{}, fmt.Errorf("extract pdf: size %d must not be negative", size)
	}
	// The size is known up front, so an over-sized document fails before the library reads any of it.
	if limits.MaxBytes > 0 && size > limits.MaxBytes {
		return Result{}, fmt.Errorf("extract pdf: %d bytes exceed the %d-byte limit: %w", size, limits.MaxBytes, ErrSizeExceeded)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, fmt.Errorf("extract pdf: %w", err)
	}

	document, err := pdf.NewReader(reader, size)
	if err != nil {
		// The library reports an encryption dictionary it cannot open through fmt.Errorf without a sentinel, so its error text keeps such a document classified as encrypted rather than malformed.
		if errors.Is(err, pdf.ErrInvalidPassword) || isEncryptionError(err) {
			return Result{}, fmt.Errorf("extract pdf: %w: %w", ErrEncrypted, err)
		}

		return Result{}, fmt.Errorf("extract pdf: %w: %w", ErrMalformed, err)
	}
	// The library opens a document whose user password is empty, so every encrypted document is rejected here instead of by the parse.
	if !document.Trailer().Key("Encrypt").IsNull() {
		return Result{}, fmt.Errorf("extract pdf: the document carries an encryption dictionary: %w", ErrEncrypted)
	}

	pages := document.NumPage()
	// The storage schema requires document_contents.page_count to be positive, so a non-positive declared count cannot satisfy it and is reported as malformed rather than a legitimately empty extraction.
	if pages <= 0 {
		return Result{}, fmt.Errorf("extract pdf: %w: the page tree declares %d pages", ErrMalformed, pages)
	}
	// NumPage reads only the page tree, so an over-long document fails before any page is parsed.
	if limits.MaxPages > 0 && pages > limits.MaxPages {
		return Result{}, fmt.Errorf("extract pdf: %d pages exceed the %d-page limit: %w", pages, limits.MaxPages, ErrPageLimitExceeded)
	}

	// The declared page count is untrusted, so the chunk slice starts at a modest capacity and grows by append rather than by the count the document claims.
	result = Result{Chunks: make([]Chunk, 0, initialChunkCapacity)}
	for number := 1; number <= pages; number++ {
		// The library offers no context hook, so the deadline is checked once per page.
		if err := ctx.Err(); err != nil {
			return Result{}, fmt.Errorf("extract pdf: page %d: %w", number, err)
		}

		documentPage := document.Page(number)
		// A page the tree cannot resolve is null, so a document that declares more pages than it holds stops at the first unresolved page instead of emitting empty chunks for the rest of the declared count.
		if documentPage.V.IsNull() {
			break
		}

		text, err := documentPage.GetPlainText(nil)
		if err != nil {
			return Result{}, fmt.Errorf("extract pdf: read page %d: %w: %w", number, ErrMalformed, err)
		}

		page := number
		result.Chunks = append(result.Chunks, Chunk{
			Index:          len(result.Chunks) + 1,
			PageNumber:     &page,
			Text:           text,
			CharacterCount: utf8.RuneCountInString(text),
		})
	}

	return result, nil
}

// encryptionErrorMarkers are fragments of the errors the pinned library returns while opening an /Encrypt dictionary, which it reports as plain text with no sentinel, so a narrow match keeps an undecryptable document classified as encrypted rather than malformed.
var encryptionErrorMarkers = []string{
	"encryption filter",
	"encryption key",
	"encryption version",
	"encryption revision",
	"encryption parameters",
	"invalid RC4 key",
	"missing ID in trailer",
}

// isEncryptionError reports whether the library failed while opening the document's encryption dictionary rather than its structure.
func isEncryptionError(err error) bool {
	text := err.Error()
	for _, marker := range encryptionErrorMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}

	return false
}
