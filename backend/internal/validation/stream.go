package validation

import "io"

type boundedReader struct {
	source io.Reader
	count  int64
	limit  int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	read, err := b.source.Read(p)
	b.count += int64(read)
	if b.count > b.limit {
		return read, ErrTooLarge
	}

	return read, err
}
