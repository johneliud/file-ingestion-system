package storage

import (
	"io"
	"math"
)

type limitedReader struct {
	source    io.Reader
	remaining int64
}

func newLimitedReader(source io.Reader, limit int64) *limitedReader {
	allowed := limit + 1
	if allowed < 0 {
		allowed = math.MaxInt64
	}

	return &limitedReader{source: source, remaining: allowed}
}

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
		return n - 1, ErrObjectTooLarge
	}

	return n, err
}
