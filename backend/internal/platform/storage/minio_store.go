package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

const (
	// maxObjectKeyLength is the longest key the object store accepts.
	maxObjectKeyLength = 1024

	// maxPartSize bounds the memory the SDK holds per part: the SDK would otherwise default to roughly 537 MiB for an upload of unknown size.
	maxPartSize int64 = 16 * 1024 * 1024

	// minPartSize is the smallest part the store accepts for any part but the last one.
	minPartSize int64 = 5 * 1024 * 1024
)

// MinioStore is an ObjectStorage implementation backed by an S3-compatible MinIO server.
type MinioStore struct {
	client         *minio.Client
	bucket         string
	partSize       int64
	maxUploadBytes int64
}

// NewMinioStore builds the MinIO-backed store; the client connects lazily, so construction never reaches the network.
func NewMinioStore(cfg config.StorageConfig) (*MinioStore, error) {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	accessKey := strings.TrimSpace(cfg.AccessKey)
	secretKey := strings.TrimSpace(cfg.SecretKey)
	bucket := strings.TrimSpace(cfg.Bucket)

	switch {
	case endpoint == "":
		return nil, errors.New("storage endpoint is required")
	case accessKey == "":
		return nil, errors.New("storage access key is required")
	case secretKey == "":
		return nil, errors.New("storage secret key is required")
	case bucket == "":
		return nil, errors.New("storage bucket is required")
	case cfg.MaxUploadBytes <= 0:
		return nil, errors.New("storage maximum upload size must be positive")
	}

	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: cfg.UseSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("create object storage client: %w", err)
	}

	return &MinioStore{
		client:         client,
		bucket:         bucket,
		partSize:       uploadPartSize(cfg.MaxUploadBytes),
		maxUploadBytes: cfg.MaxUploadBytes,
	}, nil
}

// Put streams reader into the store under key.
func (s *MinioStore) Put(ctx context.Context, key string, contentType string, size int64, reader io.Reader) error {
	if err := validateObjectKey(key); err != nil {
		return err
	}
	if reader == nil {
		return errors.New("object reader is required")
	}
	if size < 0 && size != UnknownSize {
		return fmt.Errorf("object size must be UnknownSize or a non-negative number of bytes, got %d", size)
	}
	if size != UnknownSize && size > s.maxUploadBytes {
		return fmt.Errorf("object of %d bytes exceeds the configured limit of %d bytes: %w", size, s.maxUploadBytes, ErrObjectTooLarge)
	}

	// The limited reader is what aborts a stream that did not declare its length: when it fails, the SDK aborts the multipart upload and no object is left in the bucket.
	_, err := s.client.PutObject(ctx, s.bucket, key, newLimitedReader(reader, s.maxUploadBytes), size, minio.PutObjectOptions{
		ContentType: contentType,
		PartSize:    uint64(s.partSize),
		// A content MD5 would force the SDK to buffer the whole object to compute the digest.
		SendContentMd5: false,
	})
	if err != nil {
		if errors.Is(err, ErrObjectTooLarge) {
			return fmt.Errorf("object exceeds the configured limit of %d bytes: %w", s.maxUploadBytes, ErrObjectTooLarge)
		}
		return fmt.Errorf("put object: %w", err)
	}

	return nil
}

// Get returns a reader over the object stored under key.
func (s *MinioStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := validateObjectKey(key); err != nil {
		return nil, err
	}

	object, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		if isObjectMissing(err) {
			return nil, fmt.Errorf("get object: %w", ErrObjectNotFound)
		}
		return nil, fmt.Errorf("get object: %w", err)
	}

	// The object can be removed between this call and the first read, so the reader keeps translating a missing object into ErrObjectNotFound.
	return &objectReader{object: object}, nil
}

// Delete removes the object stored under key. An object that is already absent is not an error: the SDK answers a delete with a success status either way, and a server that reports it explicitly is treated the same way.
func (s *MinioStore) Delete(ctx context.Context, key string) error {
	if err := validateObjectKey(key); err != nil {
		return err
	}

	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		if isObjectMissing(err) {
			return nil
		}
		return fmt.Errorf("delete object: %w", err)
	}

	return nil
}

// Exists reports whether an object is stored under key.
func (s *MinioStore) Exists(ctx context.Context, key string) (bool, error) {
	if err := validateObjectKey(key); err != nil {
		return false, err
	}

	if _, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{}); err != nil {
		if isObjectMissing(err) {
			return false, nil
		}
		return false, fmt.Errorf("check object existence: %w", err)
	}

	return true, nil
}

// objectReader adapts the SDK's object type to the io.ReadCloser the interface returns, so callers never see a MinIO type.
type objectReader struct {
	object *minio.Object
}

func (r *objectReader) Read(p []byte) (int, error) {
	n, err := r.object.Read(p)
	if err == nil || errors.Is(err, io.EOF) {
		return n, err
	}
	if isObjectMissing(err) {
		return n, fmt.Errorf("read object: %w", ErrObjectNotFound)
	}

	return n, fmt.Errorf("read object: %w", err)
}

func (r *objectReader) Close() error {
	if err := r.object.Close(); err != nil {
		return fmt.Errorf("close object reader: %w", err)
	}

	return nil
}

// uploadPartSize derives the part size from the configured upload limit, so a small limit never asks for a part buffer larger than the object it is allowed to be.
func uploadPartSize(maxUploadBytes int64) int64 {
	switch {
	case maxUploadBytes <= minPartSize:
		return minPartSize
	case maxUploadBytes <= maxPartSize:
		return maxUploadBytes
	default:
		return maxPartSize
	}
}

// validateObjectKey rejects keys that cannot name an object in the store.
func validateObjectKey(key string) error {
	if strings.TrimSpace(key) == "" {
		return errors.New("object key is required")
	}
	if len(key) > maxObjectKeyLength {
		return fmt.Errorf("object key must be at most %d bytes", maxObjectKeyLength)
	}

	return nil
}

// isObjectMissing reports whether err is the object store's "no such key" answer.
func isObjectMissing(err error) bool {
	if err == nil {
		return false
	}

	var response minio.ErrorResponse
	if !errors.As(err, &response) {
		return false
	}

	return response.Code == minio.NoSuchKey
}
