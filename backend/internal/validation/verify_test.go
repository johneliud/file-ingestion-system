package validation

import (
	"bytes"
	"context"
	"encoding/binary"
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

func TestVerifyStoredAcceptsEveryStoredType(t *testing.T) {
	for _, extension := range []string{ExtensionPDF, ExtensionDOCX, ExtensionXLSX, ExtensionPPTX, ExtensionTXT} {
		t.Run(strings.TrimPrefix(extension, "."), func(t *testing.T) {
			content := supportedFixtures(t)[extension]
			store := newMemoryObjectStorage()
			key := "documents/object" + extension
			store.storeObject(t, key, content)

			if err := New(1<<20).VerifyStored(context.Background(), store, key, extension, digestOf(content)); err != nil {
				t.Fatalf("VerifyStored(%q) error = %v, want none", extension, err)
			}
		})
	}
}

func TestVerifyStoredRejectsCorruptStoredObjects(t *testing.T) {
	docx := ooxmlArchive(t, ExtensionDOCX, true)

	cases := []struct {
		name      string
		extension string
		content   []byte
		want      error
	}{
		{
			name:      "a PDF without the EOF marker",
			extension: ExtensionPDF,
			content:   []byte("%PDF-1.7\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\nstartxref\n123\n"),
			want:      ErrInvalidPDF,
		},
		{
			name:      "a PDF without the trailer keyword",
			extension: ExtensionPDF,
			content:   []byte("%PDF-1.7\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n%%EOF\n"),
			want:      ErrInvalidPDF,
		},
		{
			name:      "a PDF without the header signature",
			extension: ExtensionPDF,
			content:   []byte("1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\nstartxref\n123\n%%EOF\n"),
			want:      ErrInvalidPDF,
		},
		{
			name:      "an archive without the package part",
			extension: ExtensionDOCX,
			content:   zipArchive(t, true, zipEntry{name: "word/document.xml", body: partBody("word/document.xml")}),
			want:      ErrInvalidArchive,
		},
		{
			name:      "an archive truncated before its trailer",
			extension: ExtensionDOCX,
			content:   truncatedArchive(docx, 24),
			want:      ErrInvalidArchive,
		},
		{
			name:      "an archive truncated inside its directory",
			extension: ExtensionDOCX,
			content:   truncatedArchive(docx, 4),
			want:      ErrInvalidArchive,
		},
		{
			name:      "an archive whose directory entry is unreachable",
			extension: ExtensionDOCX,
			content: patchDirectoryEntry(t, docx, contentTypesEntry, func(record []byte) {
				patchUint32(record, 42, uint32(1<<20))
			}),
			want: ErrInvalidArchive,
		},
		{
			name:      "an archive whose directory offset lies",
			extension: ExtensionDOCX,
			content: patchTrailer(t, docx, func(record []byte) {
				patchUint32(record, 16, uint32(1<<20))
			}),
			want: ErrInvalidArchive,
		},
		{
			name:      "an archive whose entry count lies",
			extension: ExtensionDOCX,
			content: patchTrailer(t, docx, func(record []byte) {
				patchUint16(record, 10, 7)
			}),
			want: ErrInvalidArchive,
		},
		{
			name:      "an archive whose trailer needs ZIP64",
			extension: ExtensionDOCX,
			content: patchTrailer(t, docx, func(record []byte) {
				patchUint16(record, 10, zip16Sentinel)
			}),
			want: ErrInvalidArchive,
		},
		{
			name:      "text with a NUL byte",
			extension: ExtensionTXT,
			content:   []byte("text with a\x00nul byte"),
			want:      ErrInvalidText,
		},
		{
			name:      "text that is not UTF-8",
			extension: ExtensionTXT,
			content:   []byte("text with \xff invalid bytes"),
			want:      ErrInvalidText,
		},
		{
			name:      "text with a broken rune continuation",
			extension: ExtensionTXT,
			content:   []byte("text with \xc3 a broken continuation"),
			want:      ErrInvalidText,
		},
		{
			name:      "text ending in a partial rune",
			extension: ExtensionTXT,
			content:   []byte("text ending in a half rune \xc3"),
			want:      ErrInvalidText,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := newMemoryObjectStorage()
			key := "documents/corrupt" + testCase.extension
			store.storeObject(t, key, testCase.content)

			err := New(1<<20).VerifyStored(context.Background(), store, key, testCase.extension, digestOf(testCase.content))
			if !errors.Is(err, testCase.want) {
				t.Fatalf("VerifyStored() error = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestVerifyStoredRejectsADigestMismatch(t *testing.T) {
	for _, extension := range []string{ExtensionPDF, ExtensionDOCX, ExtensionXLSX, ExtensionPPTX, ExtensionTXT} {
		t.Run(strings.TrimPrefix(extension, "."), func(t *testing.T) {
			content := supportedFixtures(t)[extension]
			store := newMemoryObjectStorage()
			key := "documents/mismatch" + extension
			store.storeObject(t, key, content)

			err := New(1<<20).VerifyStored(context.Background(), store, key, extension, strings.Repeat("0", 64))
			if !errors.Is(err, ErrIntegrityMismatch) {
				t.Fatalf("VerifyStored() error = %v, want %v", err, ErrIntegrityMismatch)
			}
		})
	}
}

func TestVerifyStoredReadsAStoredObjectInBoundedChunks(t *testing.T) {
	store := newMemoryObjectStorage()
	content := ooxmlArchive(t, ExtensionDOCX, true)
	const key = "documents/bounded.docx"
	store.storeObject(t, key, content)

	if err := New(1<<20).VerifyStored(context.Background(), store, key, ExtensionDOCX, digestOf(content)); err != nil {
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
		{"an object at the limit", bytes.Repeat([]byte("a"), limit)},
		{"an object past the limit", bytes.Repeat([]byte("a"), limit+1)},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := newMemoryObjectStorage()
			const key = "documents/bounded.txt"
			store.storeObject(t, key, testCase.content)

			err := New(limit).VerifyStored(context.Background(), store, key, ExtensionTXT, digestOf(testCase.content))
			if len(testCase.content) == limit && err != nil {
				t.Fatalf("VerifyStored() of an object at the limit error = %v, want none", err)
			}
			if len(testCase.content) > limit && !errors.Is(err, ErrTooLarge) {
				t.Fatalf("VerifyStored() error = %v, want %v", err, ErrTooLarge)
			}
		})
	}
}

func TestVerifyStoredEnforcesTheDecompressionLimits(t *testing.T) {
	t.Run("an archive that inflates past the uncompressed limit", func(t *testing.T) {
		bomb := zipArchive(t, true,
			zipEntry{name: contentTypesEntry, body: contentTypesBody()},
			zipEntry{name: "word/document.xml", body: zeros(8 << 20)},
		)
		store := newMemoryObjectStorage()
		const key = "documents/bomb.docx"
		store.storeObject(t, key, bomb)

		validator := Validator{MaxStoredBytes: 1 << 24, MaxUncompressedZipBytes: 4 << 20, MaxZipCompressionRatio: DefaultMaxZipCompressionRatio}
		if err := validator.VerifyStored(context.Background(), store, key, ExtensionDOCX, digestOf(bomb)); !errors.Is(err, ErrArchiveTooLarge) {
			t.Fatalf("VerifyStored() error = %v, want %v", err, ErrArchiveTooLarge)
		}
		if store.maxRead > streamChunkBytes {
			t.Errorf("the bomb check read %d bytes at once, want at most %d", store.maxRead, streamChunkBytes)
		}
	})

	t.Run("an archive that inflates too far for its compressed size", func(t *testing.T) {
		content := zipArchive(t, true,
			zipEntry{name: contentTypesEntry, body: contentTypesBody()},
			zipEntry{name: "word/document.xml", body: zeros(64 << 10)},
		)
		store := newMemoryObjectStorage()
		const key = "documents/ratio.docx"
		store.storeObject(t, key, content)

		validator := Validator{MaxStoredBytes: 1 << 22, MaxUncompressedZipBytes: 1 << 24, MaxZipCompressionRatio: 10}
		if err := validator.VerifyStored(context.Background(), store, key, ExtensionDOCX, digestOf(content)); !errors.Is(err, ErrArchiveTooLarge) {
			t.Fatalf("VerifyStored() error = %v, want %v", err, ErrArchiveTooLarge)
		}
	})

	t.Run("a stored archive does not inflate", func(t *testing.T) {
		content := ooxmlArchive(t, ExtensionDOCX, false)
		store := newMemoryObjectStorage()
		const key = "documents/stored.docx"
		store.storeObject(t, key, content)

		validator := Validator{MaxStoredBytes: 1 << 20, MaxUncompressedZipBytes: 1 << 20, MaxZipCompressionRatio: 1}
		if err := validator.VerifyStored(context.Background(), store, key, ExtensionDOCX, digestOf(content)); err != nil {
			t.Fatalf("VerifyStored() error = %v, want none", err)
		}
	})
}

func TestVerifyStoredHandlesContentThatSpansSeveralChunks(t *testing.T) {
	// The instruments hold state across chunk boundaries: a rune cut in half, a marker split by the tail window, and an archive larger than one chunk.
	text := append(bytes.Repeat([]byte("a"), streamChunkBytes-1), []byte("é and more text after the rune\n")...)
	oversizedPDF := pdfWithSize(t, streamChunkBytes*3)
	largeArchive := zipArchive(t, true,
		zipEntry{name: contentTypesEntry, body: contentTypesBody()},
		zipEntry{name: "word/document.xml", body: bytes.Repeat([]byte("<p>document text</p>\n"), 8000)},
	)

	cases := []struct {
		name      string
		extension string
		content   []byte
	}{
		{"text with a rune split across a chunk boundary", ExtensionTXT, text},
		{"a PDF whose trailer spans several chunks", ExtensionPDF, oversizedPDF},
		{"an archive larger than one chunk", ExtensionDOCX, largeArchive},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := newMemoryObjectStorage()
			key := "documents/large" + testCase.extension
			store.storeObject(t, key, testCase.content)

			if err := New(1<<22).VerifyStored(context.Background(), store, key, testCase.extension, digestOf(testCase.content)); err != nil {
				t.Fatalf("VerifyStored() error = %v, want none", err)
			}
		})
	}
}

func TestCheckAcceptsAnArchiveWhoseStructureIsVerifiedLater(t *testing.T) {
	// A missing package part is structural, not a signature failure, so the pre-upload check passes it and the stored check rejects it.
	content := zipArchive(t, false, zipEntry{name: "word/document.xml", body: partBody("word/document.xml")})

	inspection, err := Check("package.docx", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Check() error = %v, want none", err)
	}
	if inspection.Extension != ExtensionDOCX {
		t.Errorf("Extension = %q, want %q", inspection.Extension, ExtensionDOCX)
	}

	store := newMemoryObjectStorage()
	const key = "documents/package.docx"
	store.storeObject(t, key, content)
	if err := New(1<<20).VerifyStored(context.Background(), store, key, ExtensionDOCX, digestOf(content)); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("VerifyStored() error = %v, want %v", err, ErrInvalidArchive)
	}
}

func TestVerifyStoredReportsAStorageFailure(t *testing.T) {
	content := ooxmlArchive(t, ExtensionDOCX, true)

	err := New(1<<20).VerifyStored(context.Background(), &failingStorage{err: storage.ErrObjectNotFound}, "documents/missing.docx", ExtensionDOCX, digestOf(content))
	if !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("VerifyStored() error = %v, want %v", err, storage.ErrObjectNotFound)
	}
}

// patchTrailer copies an archive and hands the end-of-central-directory record to the mutation, which is how a crafted trailer is built.
func patchTrailer(t *testing.T, archive []byte, mutate func(record []byte)) []byte {
	t.Helper()

	start := findRecord(archive, zipEndOfCentralDirectorySignature)
	if start < 0 {
		t.Fatalf("the archive carries no end-of-central-directory record")
	}

	patched := append([]byte(nil), archive...)
	mutate(patched[start : start+zipEndOfCentralDirectoryBytes])

	return patched
}

// patchDirectoryEntry copies an archive and hands the central-directory record of the named entry to the mutation.
func patchDirectoryEntry(t *testing.T, archive []byte, name string, mutate func(record []byte)) []byte {
	t.Helper()

	start := findRecord(archive, zipCentralDirectorySignature)
	for start >= 0 {
		if start+zipDirectoryHeaderBytes > len(archive) {
			break
		}
		record := archive[start : start+zipDirectoryHeaderBytes]
		nameLength := int(binary.LittleEndian.Uint16(record[28:30]))
		if start+zipDirectoryHeaderBytes+nameLength <= len(archive) &&
			string(archive[start+zipDirectoryHeaderBytes:start+zipDirectoryHeaderBytes+nameLength]) == name {
			patched := append([]byte(nil), archive...)
			mutate(patched[start : start+zipDirectoryHeaderBytes])

			return patched
		}
		next := findRecord(archive[start+4:], zipCentralDirectorySignature)
		if next < 0 {
			break
		}
		start += 4 + next
	}

	t.Fatalf("the archive carries no central-directory record for %q", name)

	return nil
}
