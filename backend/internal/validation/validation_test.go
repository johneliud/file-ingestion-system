package validation

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/gabriel-vasile/mimetype"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

func TestCheckAcceptsAPDF(t *testing.T) {
	content := pdfBytes()

	inspection, err := Check("document.pdf", bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Check() error = %v, want none", err)
	}
	if inspection.Extension != ExtensionPDF {
		t.Errorf("Extension = %q, want %q", inspection.Extension, ExtensionPDF)
	}
	if want := extensionMediaTypes[ExtensionPDF]; inspection.MediaType != want {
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
}

func TestCheckRejectsContentThatDisagreesWithTheExtension(t *testing.T) {
	cases := []struct {
		name    string
		content []byte
	}{
		{"a PNG named as a PDF", pngBytes()},
		{"plain text named as a PDF", []byte("plain text content that carries no magic bytes\n")},
		{"a ZIP archive named as a PDF", []byte("PK\x03\x04 an archive rather than a PDF")},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := Check("upload.pdf", bytes.NewReader(testCase.content))
			if !errors.Is(err, ErrContentMismatch) {
				t.Fatalf("Check() error = %v, want %v", err, ErrContentMismatch)
			}
		})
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

func TestCheckRejectsFormerlySupportedExtensions(t *testing.T) {
	cases := []struct {
		filename string
		content  []byte
	}{
		{"report.docx", []byte("PK\x03\x04 a document package")},
		{"report.xlsx", []byte("PK\x03\x04 a spreadsheet package")},
		{"report.pptx", []byte("PK\x03\x04 a presentation package")},
		{"report.txt", []byte("plain text content that carries no magic bytes\n")},
	}

	for _, testCase := range cases {
		t.Run(testCase.filename, func(t *testing.T) {
			_, err := Check(testCase.filename, bytes.NewReader(testCase.content))
			if !errors.Is(err, ErrUnsupportedExtension) {
				t.Fatalf("Check(%q) error = %v, want %v", testCase.filename, err, ErrUnsupportedExtension)
			}
		})
	}
}

func TestCheckRejectsEmptyContent(t *testing.T) {
	_, err := Check("empty.pdf", bytes.NewReader(nil))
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

func TestApplyDefaultsRequiresAPositiveStoredByteLimit(t *testing.T) {
	validator := Validator{MaxStoredBytes: 1 << 20}
	if err := validator.applyDefaults(); err != nil {
		t.Fatalf("applyDefaults() error = %v, want none", err)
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
