package validation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

// memoryObjectStorage is an in-memory ObjectStorage that records the largest buffer any pass asked for, which is what shows verification reads a stored object in bounded chunks.
type memoryObjectStorage struct {
	objects  map[string][]byte
	maxRead  int
	failWith error
}

func newMemoryObjectStorage() *memoryObjectStorage {
	return &memoryObjectStorage{objects: make(map[string][]byte)}
}

// storeObject keeps the content under the key an upload would have used.
func (m *memoryObjectStorage) storeObject(t *testing.T, key string, content []byte) {
	t.Helper()

	m.objects[key] = content
}

func (m *memoryObjectStorage) Put(_ context.Context, key string, _ string, _ int64, reader io.Reader) error {
	data, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	m.objects[key] = data

	return nil
}

func (m *memoryObjectStorage) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if m.failWith != nil {
		return nil, m.failWith
	}

	content, ok := m.objects[key]
	if !ok {
		// The real store reports an absent object on the first read rather than from Get, so the fake follows the same contract.
		return io.NopCloser(failingReader{err: fmt.Errorf("get object: %w", storage.ErrObjectNotFound)}), nil
	}

	return &recordingReadCloser{reader: bytes.NewReader(content), store: m}, nil
}

func (m *memoryObjectStorage) Delete(_ context.Context, key string) error {
	delete(m.objects, key)

	return nil
}

func (m *memoryObjectStorage) Exists(_ context.Context, key string) (bool, error) {
	_, ok := m.objects[key]

	return ok, nil
}

// recordingReadCloser records the largest buffer a caller asked for while it reads a stored object.
type recordingReadCloser struct {
	reader *bytes.Reader
	store  *memoryObjectStorage
}

func (r *recordingReadCloser) Read(p []byte) (int, error) {
	if len(p) > r.store.maxRead {
		r.store.maxRead = len(p)
	}

	return r.reader.Read(p)
}

func (r *recordingReadCloser) Close() error {
	return nil
}

// failingStorage fails the first read the way a store reports a missing object, so verification surfaces a store failure rather than a validation failure.
type failingStorage struct {
	err error
}

func (f *failingStorage) Put(context.Context, string, string, int64, io.Reader) error {
	return nil
}

func (f *failingStorage) Get(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(failingReader{err: f.err}), nil
}

func (f *failingStorage) Delete(context.Context, string) error {
	return nil
}

func (f *failingStorage) Exists(context.Context, string) (bool, error) {
	return false, nil
}

// failingReader fails every read with the same error, the way a store surfaces a missing object lazily.
type failingReader struct {
	err error
}

func (f failingReader) Read([]byte) (int, error) {
	return 0, f.err
}

func TestVerifyStoredAcceptsAPDF(t *testing.T) {
	content := pdfBytes()
	store := newMemoryObjectStorage()
	const key = "documents/object.pdf"
	store.storeObject(t, key, content)

	if err := New(1<<20).VerifyStored(context.Background(), store, key, ExtensionPDF, digestOf(content)); err != nil {
		t.Fatalf("VerifyStored() error = %v, want none", err)
	}
}

func TestVerifyStoredRejectsCorruptStoredObjects(t *testing.T) {
	cases := []struct {
		name    string
		content []byte
	}{
		{
			name:    "a PDF without the EOF marker",
			content: []byte("%PDF-1.7\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\nstartxref\n123\n"),
		},
		{
			name:    "a PDF without the trailer keyword",
			content: []byte("%PDF-1.7\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n%%EOF\n"),
		},
		{
			name:    "a PDF without the header signature",
			content: []byte("1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\nstartxref\n123\n%%EOF\n"),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := newMemoryObjectStorage()
			const key = "documents/corrupt.pdf"
			store.storeObject(t, key, testCase.content)

			err := New(1<<20).VerifyStored(context.Background(), store, key, ExtensionPDF, digestOf(testCase.content))
			if !errors.Is(err, ErrInvalidPDF) {
				t.Fatalf("VerifyStored() error = %v, want %v", err, ErrInvalidPDF)
			}
		})
	}
}

func TestVerifyStoredRejectsADigestMismatch(t *testing.T) {
	content := pdfBytes()
	store := newMemoryObjectStorage()
	const key = "documents/mismatch.pdf"
	store.storeObject(t, key, content)

	err := New(1<<20).VerifyStored(context.Background(), store, key, ExtensionPDF, strings.Repeat("0", 64))
	if !errors.Is(err, ErrIntegrityMismatch) {
		t.Fatalf("VerifyStored() error = %v, want %v", err, ErrIntegrityMismatch)
	}
}

func TestVerifyStoredReadsAStoredObjectInBoundedChunks(t *testing.T) {
	store := newMemoryObjectStorage()
	content := pdfWithSize(t, streamChunkBytes*3)
	const key = "documents/bounded.pdf"
	store.storeObject(t, key, content)

	if err := New(1<<20).VerifyStored(context.Background(), store, key, ExtensionPDF, digestOf(content)); err != nil {
		t.Fatalf("VerifyStored() error = %v, want none", err)
	}

	if store.maxRead == 0 {
		t.Fatal("no read of the stored object was recorded")
	}
	if store.maxRead > streamChunkBytes {
		t.Errorf("the largest read of a stored object held %d bytes, want at most %d", store.maxRead, streamChunkBytes)
	}
}

func TestVerifyStoredEnforcesTheStoredSizeBoundary(t *testing.T) {
	const limit = 1 << 16

	cases := []struct {
		name    string
		content []byte
	}{
		{"an object at the limit", pdfWithSize(t, limit)},
		{"an object past the limit", pdfWithSize(t, limit+1)},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := newMemoryObjectStorage()
			const key = "documents/bounded.pdf"
			store.storeObject(t, key, testCase.content)

			err := New(limit).VerifyStored(context.Background(), store, key, ExtensionPDF, digestOf(testCase.content))
			if len(testCase.content) == limit && err != nil {
				t.Fatalf("VerifyStored() of an object at the limit error = %v, want none", err)
			}
			if len(testCase.content) > limit && !errors.Is(err, ErrTooLarge) {
				t.Fatalf("VerifyStored() error = %v, want %v", err, ErrTooLarge)
			}
		})
	}
}

func TestVerifyStoredHandlesContentThatSpansSeveralChunks(t *testing.T) {
	// The trailer search holds state across chunk boundaries, so the marker may be split by the tail window.
	oversizedPDF := pdfWithSize(t, streamChunkBytes*3)
	store := newMemoryObjectStorage()
	const key = "documents/large.pdf"
	store.storeObject(t, key, oversizedPDF)

	if err := New(1<<22).VerifyStored(context.Background(), store, key, ExtensionPDF, digestOf(oversizedPDF)); err != nil {
		t.Fatalf("VerifyStored() error = %v, want none", err)
	}
}

func TestVerifyStoredReportsAStorageFailure(t *testing.T) {
	content := pdfBytes()

	err := New(1<<20).VerifyStored(context.Background(), &failingStorage{err: storage.ErrObjectNotFound}, "documents/missing.pdf", ExtensionPDF, digestOf(content))
	if !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("VerifyStored() error = %v, want %v", err, storage.ErrObjectNotFound)
	}
}
