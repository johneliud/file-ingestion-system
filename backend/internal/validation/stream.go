package validation

import "io"

// countingReader tracks how many bytes of the stream have been consumed, which is how the archive walk proves every entry starts where its directory record says.
type countingReader struct {
	source io.Reader
	count  int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	read, err := c.source.Read(p)
	c.count += int64(read)

	return read, err
}

// boundedReader fails once the stream passes the limit, so a corrupted or oversized object is rejected instead of read to its end.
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

// boundedInflater counts the bytes written into it and fails once they pass the limit, so a decompression bomb is aborted mid-stream instead of buffered.
type boundedInflater struct {
	limit int64
	total int64
}

func (b *boundedInflater) Write(p []byte) (int, error) {
	b.total += int64(len(p))
	if b.total > b.limit {
		return 0, ErrArchiveTooLarge
	}

	return len(p), nil
}

// appendTail keeps only the last keep bytes of tail once chunk is appended, which bounds the memory a marker search at the end of a stream holds.
func appendTail(tail, chunk []byte, keep int) []byte {
	tail = append(tail, chunk...)
	if len(tail) > keep {
		tail = tail[len(tail)-keep:]
	}

	return tail
}
