package storage

import (
	"io"
	"math"
)

// limitedReader bounds how many bytes a Put hands to the storage SDK.
// It lets exactly the limit through and then consumes one more byte, which never reaches the caller: it only proves the stream is longer than allowed.
type limitedReader struct {
	source io.Reader
	// remaining counts the bytes still allowed, one more than the limit.
	remaining int64
}

// newLimitedReader wraps source so that reading more than limit bytes fails.
func newLimitedReader(source io.Reader, limit int64) *limitedReader {
	allowed := limit + 1
	if allowed < 0 {
		// A limit at the int64 ceiling cannot be passed, so the counter must not wrap around.
		allowed = math.MaxInt64
	}

	return &limitedReader{source: source, remaining: allowed}
}

// Read fills p from the source and fails once the stream is longer than allowed.
func (l *limitedReader) Read(p []byte) (int, error) {
	if l.remaining <= 0 {
		return 0, ErrObjectTooLarge
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}

	n, err := l.source.Read(p)
	l.remaining -= int64(n)

	if l.remaining == 0 {
		// The stream held more bytes than allowed, so the upload is aborted rather than completed with a truncated object.
		return n - 1, ErrObjectTooLarge
	}

	return n, err
}
