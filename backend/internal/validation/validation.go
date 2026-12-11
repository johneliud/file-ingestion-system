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

// ErrUnsupportedExtension reports that the extension is outside the allowlist.
var ErrUnsupportedExtension = errors.New("unsupported file extension")

// ErrContentMismatch reports that the content-derived type disagrees with the extension.
var ErrContentMismatch = errors.New("content does not match the file extension")

// ErrInvalidPDF reports that the content does not carry the structure a PDF guarantees.
var ErrInvalidPDF = errors.New("invalid PDF document")

// ErrInvalidArchive reports that the content is not a well-formed OOXML archive.
var ErrInvalidArchive = errors.New("invalid document archive")

// ErrInvalidText reports that the content is not UTF-8 text without NUL bytes.
var ErrInvalidText = errors.New("invalid text document")

// ErrArchiveTooLarge reports that an OOXML archive expands past the decompression limits.
var ErrArchiveTooLarge = errors.New("archive expands beyond the decompression limit")

// ErrTooLarge reports that the content exceeds the configured size limit.
var ErrTooLarge = errors.New("content exceeds the size limit")

// ErrIntegrityMismatch reports that the stored object does not hash to the digest computed while it streamed into the store.
var ErrIntegrityMismatch = errors.New("stored object does not match the uploaded checksum")

// ErrEmptyContent reports an upload with no bytes at all.
var ErrEmptyContent = errors.New("upload content is empty")

// ErrInvalidFilename reports a filename that cannot be stored as display metadata.
var ErrInvalidFilename = errors.New("invalid filename")

// ExtensionPDF and the other supported extensions are the allowlist from docs/database-design-specification.md section 4.3.
const (
	ExtensionPDF  = ".pdf"
	ExtensionDOCX = ".docx"
	ExtensionXLSX = ".xlsx"
	ExtensionPPTX = ".pptx"
	ExtensionTXT  = ".txt"
)

// supportedExtensions is the allowlist, in the order a rejection message lists it.
var supportedExtensions = []string{ExtensionPDF, ExtensionDOCX, ExtensionXLSX, ExtensionPPTX, ExtensionTXT}

// extensionMediaTypes maps every allowed extension onto the media type an upload of that extension carries, so the client-supplied Content-Type is never consulted.
var extensionMediaTypes = map[string]string{
	ExtensionPDF:  "application/pdf",
	ExtensionDOCX: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	ExtensionXLSX: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	ExtensionPPTX: "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	ExtensionTXT:  "text/plain; charset=utf-8",
}

// textMediaType is the root of the mimetype family every text export grades into, so a plain-text upload is compared against the family rather than one member of it.
const textMediaType = "text/plain"

// zipMediaType is the generic type mimetype falls back to when its detection window cannot reach the part that names a ZIP-based package.
const zipMediaType = "application/zip"

// PeekBytes bounds the leading bytes the pre-upload check reads, and the reader it returns continues the stream after them.
const PeekBytes = 64 << 10

// streamChunkBytes is the bound on every read a validation pass performs.
const streamChunkBytes = 32 << 10

// DefaultMaxUncompressedZipBytes and DefaultMaxZipCompressionRatio bound how far an OOXML archive may inflate, so a crafted one is aborted mid-decompression.
const (
	DefaultMaxUncompressedZipBytes int64 = 256 << 20
	DefaultMaxZipCompressionRatio        = 1000
)

// Validator checks upload content against the supported types; build one with New, and a zero decompression limit falls back to the package defaults.
type Validator struct {
	MaxStoredBytes          int64
	MaxUncompressedZipBytes int64
	MaxZipCompressionRatio  float64
}

// New builds a Validator that accepts objects of at most maxStoredBytes and applies the default decompression limits.
func New(maxStoredBytes int64) Validator {
	return Validator{
		MaxStoredBytes:          maxStoredBytes,
		MaxUncompressedZipBytes: DefaultMaxUncompressedZipBytes,
		MaxZipCompressionRatio:  DefaultMaxZipCompressionRatio,
	}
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

// matchesExtension reports whether the content-derived type agrees with the extension, which is an exact match except where mimetype cannot see the bytes that name the format.
func matchesExtension(extension string, detected *mimetype.MIME) bool {
	if mimetype.EqualsAny(detected.String(), extensionMediaTypes[extension]) {
		return true
	}

	switch extension {
	case ExtensionTXT:
		// Plain text carries no magic bytes, so any text export counts, including the ones mimetype grades text/csv, text/html or application/json.
		return inMediaTypeFamily(detected, textMediaType)
	case ExtensionDOCX, ExtensionXLSX, ExtensionPPTX:
		// A package whose type-specific part lies past the detection window grades as a generic ZIP, and VerifyStored still has to prove it is a package.
		return detected.Is(zipMediaType)
	}

	return false
}

// inMediaTypeFamily reports whether the detected type is the family type itself or one of its children, which is how a sub-type still agrees with the extension it was uploaded under.
func inMediaTypeFamily(detected *mimetype.MIME, family string) bool {
	for mediaType := detected; mediaType != nil; mediaType = mediaType.Parent() {
		if mediaType.Is(family) {
			return true
		}
	}

	return false
}

// checkSignature requires the magic bytes each supported format opens with; the post-upload structural checks are what prove the format holds.
func checkSignature(extension string, head []byte) error {
	switch extension {
	case ExtensionPDF:
		if !bytes.HasPrefix(head, []byte(pdfSignature)) {
			return fmt.Errorf("%w: the content does not start with %q", ErrInvalidPDF, pdfSignature)
		}
	case ExtensionDOCX, ExtensionXLSX, ExtensionPPTX:
		if !bytes.HasPrefix(head, []byte(zipLocalHeaderSignature)) {
			return fmt.Errorf("%w: the content does not start with the ZIP local-file signature", ErrInvalidArchive)
		}
	case ExtensionTXT:
		return checkText(head)
	}

	return nil
}

// applyDefaults fills in the decompression limits a hand-built Validator left zero, and reports a stored-byte limit that would reject every object.
func (v *Validator) applyDefaults() error {
	if v.MaxStoredBytes <= 0 {
		return errors.New("verify stored object: the stored byte limit must be positive")
	}
	if v.MaxUncompressedZipBytes <= 0 {
		v.MaxUncompressedZipBytes = DefaultMaxUncompressedZipBytes
	}
	if v.MaxZipCompressionRatio <= 0 {
		v.MaxZipCompressionRatio = DefaultMaxZipCompressionRatio
	}

	return nil
}
