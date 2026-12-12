package validation

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/gabriel-vasile/mimetype"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

// supportedFixtures returns a valid upload for each supported extension, so the accepted cases and the cross-check both come from one place.
func supportedFixtures(t *testing.T) map[string][]byte {
	t.Helper()

	return map[string][]byte{
		ExtensionPDF:  pdfBytes(),
		ExtensionDOCX: ooxmlArchive(t, ExtensionDOCX, false),
		ExtensionXLSX: ooxmlArchive(t, ExtensionXLSX, false),
		ExtensionPPTX: ooxmlArchive(t, ExtensionPPTX, false),
		ExtensionTXT:  []byte("plain text content that carries no magic bytes\n"),
	}
}

func TestCheckAcceptsEverySupportedType(t *testing.T) {
	for _, extension := range []string{ExtensionPDF, ExtensionDOCX, ExtensionXLSX, ExtensionPPTX, ExtensionTXT} {
		t.Run(strings.TrimPrefix(extension, "."), func(t *testing.T) {
			content := supportedFixtures(t)[extension]

			inspection, err := Check("document"+extension, bytes.NewReader(content))
			if err != nil {
				t.Fatalf("Check(%q) error = %v, want none", extension, err)
			}
			if inspection.Extension != extension {
				t.Errorf("Extension = %q, want %q", inspection.Extension, extension)
			}
			if want := extensionMediaTypes[extension]; inspection.MediaType != want {
				t.Errorf("MediaType = %q, want %q", inspection.MediaType, want)
			}

			// The returned content continues the stream after the peek, so the caller stores the whole upload.
			stored, err := io.ReadAll(inspection.Content)
			if err != nil {
				t.Fatalf("read continuation error = %v", err)
			}
			if !bytes.Equal(stored, content) {
				t.Errorf("the continuation holds %d bytes, want the full %d of the upload", len(stored), len(content))
			}
		})
	}
}

func TestCheckRejectsContentThatDisagreesWithTheExtension(t *testing.T) {
	fixtures := supportedFixtures(t)

	cases := []struct {
		name      string
		extension string
		content   []byte
	}{
		{"pdf extension with a document archive", ExtensionPDF, fixtures[ExtensionDOCX]},
		{"docx extension with a spreadsheet archive", ExtensionDOCX, fixtures[ExtensionXLSX]},
		{"xlsx extension with presentation content", ExtensionXLSX, fixtures[ExtensionPPTX]},
		{"pptx extension with a PDF", ExtensionPPTX, fixtures[ExtensionPDF]},
		{"txt extension with a PDF", ExtensionTXT, fixtures[ExtensionPDF]},
		{"txt extension with a document archive", ExtensionTXT, fixtures[ExtensionDOCX]},
		{"txt extension with a PNG", ExtensionTXT, pngBytes()},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := Check("upload"+testCase.extension, bytes.NewReader(testCase.content))
			if !errors.Is(err, ErrContentMismatch) {
				t.Fatalf("Check() error = %v, want %v", err, ErrContentMismatch)
			}
		})
	}
}

func TestCheckAcceptsTextualExportsUploadedAsTxt(t *testing.T) {
	// mimetype grades text into sub-types, so a .txt upload only has to sit in the text family for the NUL and UTF-8 checks to decide the rest.
	cases := []struct {
		name    string
		content []byte
	}{
		{"csv", []byte("name,value\nalpha,1\nbeta,2\n")},
		{"json", []byte(`{"a": 1, "b": [1, 2, 3]}`)},
		{"xml", []byte(`<?xml version="1.0" encoding="UTF-8"?><root><child>text</child></root>`)},
		{"html", []byte("<!DOCTYPE html>\n<html><head><title>t</title></head><body><p>hi</p></body></html>\n")},
		{"tsv", []byte("name\tvalue\nalpha\t1\nbeta\t2\n")},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			inspection, err := Check("export.txt", bytes.NewReader(testCase.content))
			if err != nil {
				t.Fatalf("Check() error = %v, want none", err)
			}
			if inspection.Extension != ExtensionTXT {
				t.Errorf("Extension = %q, want %q", inspection.Extension, ExtensionTXT)
			}

			stored, err := io.ReadAll(inspection.Content)
			if err != nil {
				t.Fatalf("read continuation error = %v", err)
			}
			if !bytes.Equal(stored, testCase.content) {
				t.Errorf("the continuation holds %d bytes, want the full %d of the upload", len(stored), len(testCase.content))
			}
		})
	}
}

func TestCheckAcceptsAnArchiveWhoseTypePartLiesPastTheDetectionWindow(t *testing.T) {
	// mimetype reads only its first 3072 bytes, so an incompressible first entry hides the type-specific part and the archive grades as a generic ZIP that the stored check still has to approve.
	content := zipArchive(t, false,
		zipEntry{name: contentTypesEntry, body: append(contentTypesBody(), incompressibleBytes(8<<10)...)},
		zipEntry{name: "word/document.xml", body: partBody("word/document.xml")},
	)
	if detected := mimetype.Detect(content[:min(len(content), PeekBytes)]).String(); detected != zipMediaType {
		t.Fatalf("mimetype grades the archive %q, want %q", detected, zipMediaType)
	}

	inspection, err := Check("document.docx", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Check() error = %v, want none", err)
	}
	if inspection.Extension != ExtensionDOCX {
		t.Errorf("Extension = %q, want %q", inspection.Extension, ExtensionDOCX)
	}

	store := newMemoryObjectStorage()
	const key = "documents/document.docx"
	store.storeObject(t, key, content)
	if err := New(1<<20).VerifyStored(context.Background(), store, key, ExtensionDOCX, digestOf(content)); err != nil {
		t.Fatalf("VerifyStored() error = %v, want none", err)
	}
}

func TestCheckAcceptsAnArchiveTheExtensionDoesNotName(t *testing.T) {
	// A generic ZIP is no package the extension names, so the peek passes it on the signature and the stored check rejects it.
	content := zipArchive(t, false, zipEntry{name: "data.bin", body: zeros(1024)})

	inspection, err := Check("slides.pptx", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Check() error = %v, want none", err)
	}
	if inspection.Extension != ExtensionPPTX {
		t.Errorf("Extension = %q, want %q", inspection.Extension, ExtensionPPTX)
	}

	store := newMemoryObjectStorage()
	const key = "documents/slides.pptx"
	store.storeObject(t, key, content)
	if err := New(1<<20).VerifyStored(context.Background(), store, key, ExtensionPPTX, digestOf(content)); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("VerifyStored() error = %v, want %v", err, ErrInvalidArchive)
	}
}

func TestCheckRejectsAPDFWithoutTheLeadingSignature(t *testing.T) {
	// mimetype accepts a line break or a byte-order mark before the signature, so the media check passes those bytes and the signature check rejects them.
	cases := []struct {
		name    string
		content []byte
	}{
		{"a newline before the signature", append([]byte("\n"), pdfBytes()...)},
		{"a byte-order mark before the signature", append([]byte("\xef\xbb\xbf"), pdfBytes()...)},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if detected := mimetype.Detect(testCase.content).String(); !mimetype.EqualsAny(detected, extensionMediaTypes[ExtensionPDF]) {
				t.Fatalf("mimetype grades the content %q, want %q", detected, extensionMediaTypes[ExtensionPDF])
			}

			if _, err := Check("report.pdf", bytes.NewReader(testCase.content)); !errors.Is(err, ErrInvalidPDF) {
				t.Fatalf("Check() error = %v, want %v", err, ErrInvalidPDF)
			}
		})
	}
}

func TestCheckRejectsAnArchivePrefixedWithNulBytes(t *testing.T) {
	// NUL bytes grade as binary rather than a ZIP-based package, so the mismatch check rejects the upload before the store ever sees it.
	content := append(bytes.Repeat([]byte{0}, 128), ooxmlArchive(t, ExtensionDOCX, false)...)

	if _, err := Check("document.docx", bytes.NewReader(content)); !errors.Is(err, ErrContentMismatch) {
		t.Fatalf("Check() error = %v, want %v", err, ErrContentMismatch)
	}
}

func TestCheckRejectsUnsupportedExtensions(t *testing.T) {
	for _, filename := range []string{"archive.tar.gz", "photo.jpeg", "report.exe", "noextension", "report.pdf.exe"} {
		t.Run(filename, func(t *testing.T) {
			_, err := Check(filename, bytes.NewReader([]byte("anything")))
			if !errors.Is(err, ErrUnsupportedExtension) {
				t.Fatalf("Check(%q) error = %v, want %v", filename, err, ErrUnsupportedExtension)
			}
		})
	}
}

func TestCheckRejectsEmptyContent(t *testing.T) {
	_, err := Check("empty.txt", bytes.NewReader(nil))
	if !errors.Is(err, ErrEmptyContent) {
		t.Fatalf("Check() error = %v, want %v", err, ErrEmptyContent)
	}
}

func TestCheckAcceptsEveryPeekBoundarySize(t *testing.T) {
	for _, total := range []int{64, PeekBytes - 1, PeekBytes, PeekBytes + 1} {
		t.Run("", func(t *testing.T) {
			content := pdfWithSize(t, total)

			inspection, err := Check("boundary.pdf", bytes.NewReader(content))
			if err != nil {
				t.Fatalf("Check() of a %d byte PDF error = %v, want none", total, err)
			}

			stored, err := io.ReadAll(inspection.Content)
			if err != nil {
				t.Fatalf("read continuation error = %v", err)
			}
			if !bytes.Equal(stored, content) {
				t.Errorf("the continuation of a %d byte upload holds %d bytes", total, len(stored))
			}
		})
	}
}

func TestCheckRejectsTextWithBinaryBytes(t *testing.T) {
	// A NUL byte is already binary to the media-type detection, so the cross-check rejects that one before the text check sees it.
	cases := []struct {
		name    string
		content []byte
		want    error
	}{
		{"nul byte", []byte("text with a\x00nul byte"), ErrContentMismatch},
		{"invalid utf-8", []byte{0x66, 0x6f, 0x6f, 0xff, 0x62, 0x61, 0x72}, ErrInvalidText},
		{"truncated rune", []byte("text ending in a half rune \xc3"), ErrInvalidText},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := Check("text.txt", bytes.NewReader(testCase.content))
			if !errors.Is(err, testCase.want) {
				t.Fatalf("Check() error = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestApplyDefaultsFillsInTheDecompressionLimits(t *testing.T) {
	validator := Validator{MaxStoredBytes: 1 << 20}
	if err := validator.applyDefaults(); err != nil {
		t.Fatalf("applyDefaults() error = %v, want none", err)
	}
	if validator.MaxUncompressedZipBytes != DefaultMaxUncompressedZipBytes {
		t.Errorf("MaxUncompressedZipBytes = %d, want %d", validator.MaxUncompressedZipBytes, DefaultMaxUncompressedZipBytes)
	}
	if validator.MaxZipCompressionRatio != DefaultMaxZipCompressionRatio {
		t.Errorf("MaxZipCompressionRatio = %v, want %v", validator.MaxZipCompressionRatio, DefaultMaxZipCompressionRatio)
	}

	invalid := Validator{}
	if err := invalid.applyDefaults(); err == nil {
		t.Error("applyDefaults() of a zero stored-byte limit error = nil, want a failure")
	}
}

func TestVerifyStoredRejectsAnUnusableRequest(t *testing.T) {
	ctx := context.Background()
	validator := New(1 << 20)

	if err := validator.VerifyStored(ctx, newMemoryObjectStorage(), "documents/any.pdf", ExtensionPDF, ""); err == nil {
		t.Error("VerifyStored() of an empty expected digest error = nil, want a failure")
	}
	if err := validator.VerifyStored(ctx, newMemoryObjectStorage(), "documents/any.doc", ".doc", "abc"); !errors.Is(err, ErrUnsupportedExtension) {
		t.Errorf("VerifyStored() of an unsupported extension error = %v, want %v", err, ErrUnsupportedExtension)
	}
	if err := (Validator{}).VerifyStored(ctx, newMemoryObjectStorage(), "documents/any.pdf", ExtensionPDF, "abc"); err == nil {
		t.Error("VerifyStored() of a zero byte limit error = nil, want a failure")
	}
}

func TestStoredObjectSurfacesAStoreFailureOnRead(t *testing.T) {
	// A store reports an absent object on the first read rather than from Get, so the failure must reach the caller through the read.
	reader, err := storedObject(context.Background(), &failingStorage{err: storage.ErrObjectNotFound}, "documents/missing.pdf")
	if err != nil {
		t.Fatalf("storedObject() error = %v, want a reader that fails on read", err)
	}
	// The assertion below reads the failure, so a close failure cannot change the test outcome.
	defer func() { _ = reader.Close() }()

	if _, err := reader.Read(make([]byte, 8)); !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("Read() error = %v, want %v", err, storage.ErrObjectNotFound)
	}
}

func TestVerifyStoredReportsAMissingStoredObject(t *testing.T) {
	err := New(1<<20).VerifyStored(context.Background(), newMemoryObjectStorage(), "documents/absent.pdf", ExtensionPDF, digestOf(pdfBytes()))
	if !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("VerifyStored() error = %v, want %v", err, storage.ErrObjectNotFound)
	}
}
