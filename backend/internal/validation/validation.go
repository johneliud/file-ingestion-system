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
	ErrUnsupportedExtension = errors.New("unsupported file extension")

	ErrContentMismatch = errors.New("content does not match the file extension")

	ErrInvalidPDF = errors.New("invalid PDF document")

	ErrTooLarge = errors.New("content exceeds the size limit")

	ErrIntegrityMismatch = errors.New("stored object does not match the uploaded checksum")

	ErrEmptyContent = errors.New("upload content is empty")

	ErrInvalidFilename = errors.New("invalid filename")
)

const ExtensionPDF = ".pdf"

var supportedExtensions = []string{ExtensionPDF}

var extensionMediaTypes = map[string]string{
	ExtensionPDF: "application/pdf",
}

const (
	PeekBytes = 64 << 10

	streamChunkBytes = 32 << 10
)

type Validator struct {
	MaxStoredBytes int64
}

// New builds a Validator that accepts objects of at most maxStoredBytes.
func New(maxStoredBytes int64) Validator {
	return Validator{MaxStoredBytes: maxStoredBytes}
}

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

func matchesExtension(extension string, detected *mimetype.MIME) bool {
	return mimetype.EqualsAny(detected.String(), extensionMediaTypes[extension])
}

func checkSignature(extension string, head []byte) error {
	if extension == ExtensionPDF && !bytes.HasPrefix(head, []byte(pdfSignature)) {
		return fmt.Errorf("%w: the content does not start with %q", ErrInvalidPDF, pdfSignature)
	}

	return nil
}

func (v *Validator) applyDefaults() error {
	if v.MaxStoredBytes <= 0 {
		return errors.New("verify stored object: the stored byte limit must be positive")
	}

	return nil
}
