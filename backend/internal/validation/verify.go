package validation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

// VerifyStored reads the stored object back through the storage interface in bounded chunks, re-validates the structure the extension promises, and proves it hashes to wantSHA256, the digest computed while it streamed into the store.
func (v Validator) VerifyStored(ctx context.Context, store storage.ObjectStorage, key, extension, wantSHA256 string) error {
	if err := v.applyDefaults(); err != nil {
		return err
	}
	if wantSHA256 == "" {
		return errors.New("verify stored object: the expected SHA-256 digest is required")
	}

	switch strings.ToLower(extension) {
	case ExtensionPDF:
		return v.verifyPDF(ctx, store, key, wantSHA256)
	case ExtensionDOCX, ExtensionXLSX, ExtensionPPTX:
		return v.verifyArchive(ctx, store, key, wantSHA256)
	case ExtensionTXT:
		return v.verifyText(ctx, store, key, wantSHA256)
	default:
		return fmt.Errorf("%w: %q, want one of %s", ErrUnsupportedExtension, extension, strings.Join(supportedExtensions, ", "))
	}
}

// storedObject opens the stored object for reading; the caller must close it.
func storedObject(ctx context.Context, store storage.ObjectStorage, key string) (io.ReadCloser, error) {
	reader, err := store.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("open stored object: %w", err)
	}

	return reader, nil
}

// readAndHash streams the stored object once into the inspectors and returns its hex digest, failing when the object passes the configured size limit.
func readAndHash(ctx context.Context, store storage.ObjectStorage, key string, maxBytes int64, inspectors ...io.Writer) (string, error) {
	reader, err := storedObject(ctx, store, key)
	if err != nil {
		return "", err
	}
	// The copy reports every failure through its error, so a close failure cannot change the verdict.
	defer func() { _ = reader.Close() }()

	digester := sha256.New()
	writers := make([]io.Writer, 0, len(inspectors)+1)
	writers = append(writers, digester)
	writers = append(writers, inspectors...)

	if _, err := io.Copy(io.MultiWriter(writers...), &boundedReader{source: reader, limit: maxBytes}); err != nil {
		if errors.Is(err, ErrTooLarge) {
			return "", fmt.Errorf("stored object holds more than %d bytes: %w", maxBytes, ErrTooLarge)
		}
		return "", fmt.Errorf("read stored object: %w", err)
	}

	return hex.EncodeToString(digester.Sum(nil)), nil
}

// compareDigest reports a stored object that does not hash to the digest computed while it streamed into the store.
func compareDigest(actual, want string) error {
	if !strings.EqualFold(actual, want) {
		return fmt.Errorf("%w: the stored object hashes to %s, want %s", ErrIntegrityMismatch, actual, want)
	}

	return nil
}

// verifyPDF streams the stored PDF once, hashing it while the trailer check runs, and compares the digest first so a corrupted object is an integrity failure.
func (v Validator) verifyPDF(ctx context.Context, store storage.ObjectStorage, key, wantSHA256 string) error {
	var trailer pdfTrailer
	digest, err := readAndHash(ctx, store, key, v.MaxStoredBytes, &trailer)
	if err != nil {
		return err
	}
	if err := compareDigest(digest, wantSHA256); err != nil {
		return err
	}

	return trailer.validate()
}

// verifyText streams the stored text once, hashing it while the UTF-8 and NUL checks run.
func (v Validator) verifyText(ctx context.Context, store storage.ObjectStorage, key, wantSHA256 string) error {
	var text textInspector
	digest, err := readAndHash(ctx, store, key, v.MaxStoredBytes, &text)
	if err != nil {
		return err
	}
	if err := compareDigest(digest, wantSHA256); err != nil {
		return err
	}

	return text.validate()
}
