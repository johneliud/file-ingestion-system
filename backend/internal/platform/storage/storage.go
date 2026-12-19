package storage

import (
	"context"
	"errors"
	"io"
)

const UnknownSize int64 = -1

var (
	ErrObjectNotFound = errors.New("object not found")

	ErrObjectTooLarge = errors.New("object exceeds the configured size limit")
)

type ObjectStorage interface {
	Put(ctx context.Context, key string, contentType string, size int64, reader io.Reader) error

	Get(ctx context.Context, key string) (io.ReadCloser, error)

	Delete(ctx context.Context, key string) error

	Exists(ctx context.Context, key string) (bool, error)
}
