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

const initialChunkCapacity = 8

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
	if limits.MaxBytes > 0 && size > limits.MaxBytes {
		return Result{}, fmt.Errorf("extract pdf: %d bytes exceed the %d-byte limit: %w", size, limits.MaxBytes, ErrSizeExceeded)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, fmt.Errorf("extract pdf: %w", err)
	}

	document, err := pdf.NewReader(reader, size)
	if err != nil {
		if errors.Is(err, pdf.ErrInvalidPassword) || isEncryptionError(err) {
			return Result{}, fmt.Errorf("extract pdf: %w: %w", ErrEncrypted, err)
		}

		return Result{}, fmt.Errorf("extract pdf: %w: %w", ErrMalformed, err)
	}
	if !document.Trailer().Key("Encrypt").IsNull() {
		return Result{}, fmt.Errorf("extract pdf: the document carries an encryption dictionary: %w", ErrEncrypted)
	}

	pages := document.NumPage()
	if pages <= 0 {
		return Result{}, fmt.Errorf("extract pdf: %w: the page tree declares %d pages", ErrMalformed, pages)
	}
	if limits.MaxPages > 0 && pages > limits.MaxPages {
		return Result{}, fmt.Errorf("extract pdf: %d pages exceed the %d-page limit: %w", pages, limits.MaxPages, ErrPageLimitExceeded)
	}

	result = Result{Chunks: make([]Chunk, 0, initialChunkCapacity)}
	for number := 1; number <= pages; number++ {
		if err := ctx.Err(); err != nil {
			return Result{}, fmt.Errorf("extract pdf: page %d: %w", number, err)
		}

		documentPage := document.Page(number)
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

var encryptionErrorMarkers = []string{
	"encryption filter",
	"encryption key",
	"encryption version",
	"encryption revision",
	"encryption parameters",
	"invalid RC4 key",
	"missing ID in trailer",
}

func isEncryptionError(err error) bool {
	text := err.Error()
	for _, marker := range encryptionErrorMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}

	return false
}
