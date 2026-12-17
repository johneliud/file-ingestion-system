package validation

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/gabriel-vasile/mimetype"
)

var (
	// ErrUnsupportedExtension reports that the extension is outside the allowlist.
	ErrUnsupportedExtension = errors.New("unsupported file extension")

	// ErrContentMismatch reports that the content-derived type disagrees with the extension.
	ErrContentMismatch = errors.New("content does not match the file extension")

	// ErrInvalidPDF reports that the content does not carry the structure a PDF guarantees.
	ErrInvalidPDF = errors.New("invalid PDF document")

	// ErrTooLarge reports that the content exceeds the configured size limit.
	ErrTooLarge = errors.New("content exceeds the size limit")

	// ErrIntegrityMismatch reports that the stored object does not hash to the digest computed while it streamed into the store.
	ErrIntegrityMismatch = errors.New("stored object does not match the uploaded checksum")

	// ErrEmptyContent reports an upload with no bytes at all.
	ErrEmptyContent = errors.New("upload content is empty")

	// ErrInvalidFilename reports a filename that cannot be stored as display metadata.
	ErrInvalidFilename = errors.New("invalid filename")
)

// ExtensionPDF is the only supported upload extension, the allowlist from docs/database-design-specification.md section 4.3.
const ExtensionPDF = ".pdf"

// supportedExtensions is the allowlist, in the order a rejection message lists it.
var supportedExtensions = []string{ExtensionPDF}

// extensionMediaTypes maps every allowed extension onto the media type an upload of that extension carries, so the client-supplied Content-Type is never consulted.
var extensionMediaTypes = map[string]string{
	ExtensionPDF: "application/pdf",
}

const (
	// PeekBytes bounds the leading bytes the pre-upload check reads, and the reader it returns continues the stream after them.
	PeekBytes = 64 << 10

	// streamChunkBytes is the bound on every read a validation pass performs.
	streamChunkBytes = 32 << 10
)

// Validator checks upload content against the supported types; build one with New.
type Validator struct {
	MaxStoredBytes int64
}

// New builds a Validator that accepts objects of at most maxStoredBytes.
func New(maxStoredBytes int64) Validator {
	return Validator{MaxStoredBytes: maxStoredBytes}
}

// Inspection reports what the streaming pre-upload checks concluded about an upload.
type Inspection struct {
	Extension string
	MediaType string
	Content   io.Reader
}

// Check runs the pre-upload checks a bounded leading peek can settle: the extension allowlist, the content-derived media type cross-check, and the format signature.
func Check(filename string, stream io.Reader) (Inspection, error) {
	extension := strings.ToLower(filepath.Ext(filename))
	mediaType, ok := extensionMediaTypes[extension]
	if !ok {
		return Inspection{}, fmt.Errorf("%w: %q, want one of %s", ErrUnsupportedExtension, extension, strings.Join(supportedExtensions, ", "))
	}

	head := make([]byte, PeekBytes)
	read, readErr := io.ReadFull(stream, head)
	head = head[:read]
	if read == 0 {
		return Inspection{}, fmt.Errorf("read leading bytes of the upload: %w", ErrEmptyContent)
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return Inspection{}, fmt.Errorf("read leading bytes of the upload: %w", readErr)
	}

	detected := mimetype.Detect(head)
	if !matchesExtension(extension, detected) {
		return Inspection{}, fmt.Errorf("%w: %q content detected for a %s upload", ErrContentMismatch, detected.String(), extension)
	}
	if err := checkSignature(extension, head); err != nil {
		return Inspection{}, err
	}

	return Inspection{
		Extension: extension,
		MediaType: mediaType,
		Content:   io.MultiReader(bytes.NewReader(head), stream),
	}, nil
}

// matchesExtension reports whether the content-derived type agrees with the extension.
func matchesExtension(extension string, detected *mimetype.MIME) bool {
	return mimetype.EqualsAny(detected.String(), extensionMediaTypes[extension])
}

// checkSignature requires the magic bytes each supported format opens with; the post-upload structural checks are what prove the format holds.
func checkSignature(extension string, head []byte) error {
	if extension == ExtensionPDF && !bytes.HasPrefix(head, []byte(pdfSignature)) {
		return fmt.Errorf("%w: the content does not start with %q", ErrInvalidPDF, pdfSignature)
	}

	return nil
}

// applyDefaults reports a stored-byte limit that would reject every object.
func (v *Validator) applyDefaults() error {
	if v.MaxStoredBytes <= 0 {
		return errors.New("verify stored object: the stored byte limit must be positive")
	}

	return nil
}
