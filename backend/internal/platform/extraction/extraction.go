package extraction

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ErrUnsupportedFormat reports that no extractor is registered for the document's file extension.
var ErrUnsupportedFormat = errors.New("unsupported document format")

// ErrSizeExceeded reports that the document is larger than the extraction size limit allows.
var ErrSizeExceeded = errors.New("document exceeds the extraction size limit")

// ErrPageLimitExceeded reports that the document holds more pages than the extraction page limit allows.
var ErrPageLimitExceeded = errors.New("document exceeds the extraction page limit")

// ErrMalformed reports that the document does not hold the structure its format guarantees.
var ErrMalformed = errors.New("malformed document")

// ErrEncrypted reports that the document is encrypted, which extraction does not attempt to decrypt.
var ErrEncrypted = errors.New("encrypted document")

// Limits bounds the work one extraction may perform; the deadline travels in the caller's context, and a limit that is not positive leaves that bound unrestricted.
type Limits struct {
	MaxBytes int64
	MaxPages int
}

// Chunk is one piece of extracted text in reading order, numbered from one and naming the page it came from when the format has pages.
type Chunk struct {
	Index          int
	PageNumber     *int
	Text           string
	CharacterCount int
}

// Result is what one extraction produced; a text-free page yields a chunk with empty text, and a format without pages may yield no chunks.
type Result struct {
	Chunks []Chunk
}

// Extractor pulls ordered text chunks out of one document format, registered under the file extension it reads.
type Extractor interface {
	// Format returns the file extension the extractor reads, one of the allowlist in the validation package.
	Format() string

	// Extract reads the document behind reader, whose size must be the exact byte length of the document.
	Extract(ctx context.Context, reader io.ReaderAt, size int64, limits Limits) (Result, error)
}

// Engine dispatches an extraction to the extractor registered for the document's file extension.
type Engine struct {
	extractors map[string]Extractor
}

// NewEngine builds an engine over the extractors, refusing two extractors registered for the same format.
func NewEngine(extractors ...Extractor) (*Engine, error) {
	registered := make(map[string]Extractor, len(extractors))
	for _, extractor := range extractors {
		format := extractor.Format()
		if _, exists := registered[format]; exists {
			return nil, fmt.Errorf("create extraction engine: two extractors registered for format %q", format)
		}
		registered[format] = extractor
	}

	return &Engine{extractors: registered}, nil
}

// Extract reads the document behind reader, dispatching to the extractor the extension names and reporting ErrUnsupportedFormat when no extractor is registered for it.
func (e *Engine) Extract(ctx context.Context, extension string, reader io.ReaderAt, size int64, limits Limits) (Result, error) {
	extractor, ok := e.extractors[extension]
	if !ok {
		return Result{}, fmt.Errorf("extract document: extension %q: %w", extension, ErrUnsupportedFormat)
	}

	return extractor.Extract(ctx, reader, size, limits)
}
