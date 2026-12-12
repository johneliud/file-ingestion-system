package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
)

// fakeObjectStorage is an in-memory ObjectStorage that enforces the same documented rules as the MinIO adapter.
type fakeObjectStorage struct {
	objects        map[string]fakeObject
	maxUploadBytes int64
}

type fakeObject struct {
	contentType string
	data        []byte
}

func newFakeObjectStorage(maxUploadBytes int64) *fakeObjectStorage {
	return &fakeObjectStorage{
		objects:        make(map[string]fakeObject),
		maxUploadBytes: maxUploadBytes,
	}
}

func (f *fakeObjectStorage) Put(_ context.Context, key string, contentType string, size int64, reader io.Reader) error {
	if err := validateObjectKey(key); err != nil {
		return err
	}
	if reader == nil {
		return errors.New("object reader is required")
	}
	if size < 0 && size != UnknownSize {
		return fmt.Errorf("object size must be UnknownSize or a non-negative number of bytes, got %d", size)
	}
	if size != UnknownSize && size > f.maxUploadBytes {
		return fmt.Errorf("object of %d bytes exceeds the configured limit of %d bytes: %w", size, f.maxUploadBytes, ErrObjectTooLarge)
	}

	data, err := io.ReadAll(newLimitedReader(reader, f.maxUploadBytes))
	if err != nil {
		if errors.Is(err, ErrObjectTooLarge) {
			return fmt.Errorf("object exceeds the configured limit of %d bytes: %w", f.maxUploadBytes, ErrObjectTooLarge)
		}
		return fmt.Errorf("read object stream: %w", err)
	}
	if size != UnknownSize && int64(len(data)) != size {
		return fmt.Errorf("stream held %d bytes, want %d", len(data), size)
	}

	f.objects[key] = fakeObject{contentType: contentType, data: data}

	return nil
}

func (f *fakeObjectStorage) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if err := validateObjectKey(key); err != nil {
		return nil, err
	}

	object, ok := f.objects[key]
	if !ok {
		// The real store issues the request lazily, so the failure surfaces on the first read.
		return errorReadCloser{err: fmt.Errorf("get object: %w", ErrObjectNotFound)}, nil
	}

	return io.NopCloser(bytes.NewReader(object.data)), nil
}

func (f *fakeObjectStorage) Delete(_ context.Context, key string) error {
	if err := validateObjectKey(key); err != nil {
		return err
	}

	delete(f.objects, key)

	return nil
}

func (f *fakeObjectStorage) Exists(_ context.Context, key string) (bool, error) {
	if err := validateObjectKey(key); err != nil {
		return false, err
	}

	_, ok := f.objects[key]

	return ok, nil
}

// errorReadCloser fails every read with the same error.
type errorReadCloser struct {
	err error
}

func (e errorReadCloser) Read([]byte) (int, error) {
	return 0, e.err
}

func (e errorReadCloser) Close() error {
	return nil
}
