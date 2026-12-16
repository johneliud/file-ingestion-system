package storage

import (
	"context"
	"errors"
	"io"
)

// UnknownSize is the size a caller passes to Put when the length of the stream is not known up front.
const UnknownSize int64 = -1

var (
	// ErrObjectNotFound reports that no object is stored under the requested key.
	ErrObjectNotFound = errors.New("object not found")

	// ErrObjectTooLarge reports that a stream handed to Put held more bytes than the configured limit.
	ErrObjectTooLarge = errors.New("object exceeds the configured size limit")
)

// ObjectStorage is the object-storage contract the backend depends on; every method takes a context so cancellation and deadlines propagate to the storage request.
type ObjectStorage interface {
	// Put stores the stream under key. A stream that exceeds the configured size limit aborts the upload and leaves no object.
	Put(ctx context.Context, key string, contentType string, size int64, reader io.Reader) error

	// Get returns a streaming reader whose memory use stays flat regardless of object size; callers must read to EOF or Close, and a key with no stored object reports ErrObjectNotFound on the first read.
	Get(ctx context.Context, key string) (io.ReadCloser, error)

	// Delete removes the object stored under key. Deleting an absent object succeeds, so the operation stays idempotent.
	Delete(ctx context.Context, key string) error

	// Exists reports whether an object is stored under key.
	Exists(ctx context.Context, key string) (bool, error)
}
