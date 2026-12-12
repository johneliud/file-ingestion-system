package validation

import (
	"bytes"
	"fmt"
	"unicode/utf8"
)

// textInspector rejects NUL bytes and invalid UTF-8 while streaming, so a text upload cannot smuggle binary content.
type textInspector struct {
	// pending holds the trailing bytes of a rune the current chunk cut in half, so it never grows past one rune.
	pending []byte
}

// Write inspects one chunk of the text stream, consuming whole runes and keeping only the split one for the next chunk.
func (t *textInspector) Write(chunk []byte) (int, error) {
	if bytes.IndexByte(chunk, 0) >= 0 {
		return 0, fmt.Errorf("%w: the content contains a NUL byte", ErrInvalidText)
	}
	t.pending = append(t.pending, chunk...)

	for utf8.FullRune(t.pending) {
		character, size := utf8.DecodeRune(t.pending)
		if character == utf8.RuneError && size == 1 {
			return 0, fmt.Errorf("%w: the content is not valid UTF-8", ErrInvalidText)
		}
		t.pending = t.pending[size:]
	}

	return len(chunk), nil
}

// validate reports whether every chunk of the stream was valid UTF-8; bytes still pending at the end are an incomplete final rune.
func (t *textInspector) validate() error {
	if len(t.pending) > 0 {
		return fmt.Errorf("%w: the content ends with an incomplete UTF-8 rune", ErrInvalidText)
	}

	return nil
}

// checkText validates a complete byte slice as UTF-8 text without NUL bytes.
func checkText(content []byte) error {
	if bytes.IndexByte(content, 0) >= 0 {
		return fmt.Errorf("%w: the content contains a NUL byte", ErrInvalidText)
	}
	if !utf8.Valid(content) {
		return fmt.Errorf("%w: the content is not valid UTF-8", ErrInvalidText)
	}

	return nil
}
