package extraction

import (
	"context"
	"errors"
	"fmt"
	"io"
)

var (
	ErrUnsupportedFormat = errors.New("unsupported document format")

	ErrSizeExceeded = errors.New("document exceeds the extraction size limit")

	ErrPageLimitExceeded = errors.New("document exceeds the extraction page limit")

	ErrMalformed = errors.New("malformed document")

	ErrEncrypted = errors.New("encrypted document")
)

type Limits struct {
	MaxBytes int64
	MaxPages int
}

type Chunk struct {
	Index          int
	PageNumber     *int
	Text           string
	CharacterCount int
}

type Result struct {
	Chunks []Chunk
}

type Extractor interface {
	Format() string

	Extract(ctx context.Context, reader io.ReaderAt, size int64, limits Limits) (Result, error)
}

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
