package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// These tests follow the TEST_DATABASE_URL convention: they run only when the storage environment is exported, and skip with a clear message when it is not.

const (
	storageEndpointVariable  = "STORAGE_ENDPOINT"
	storageAccessKeyVariable = "STORAGE_ACCESS_KEY"
	storageSecretKeyVariable = "STORAGE_SECRET_KEY"
	storageBucketVariable    = "STORAGE_BUCKET"
	storageUseSSLVariable    = "STORAGE_USE_SSL"

	// integrationTestRegion is the region the test bucket is created in; MinIO accepts it without a bucket-location lookup.
	integrationTestRegion = "us-east-1"
)

// storageTestConfig builds the storage configuration from the environment and skips the test when it is incomplete.
func storageTestConfig(t *testing.T) config.StorageConfig {
	t.Helper()

	endpoint := strings.TrimSpace(os.Getenv(storageEndpointVariable))
	accessKey := strings.TrimSpace(os.Getenv(storageAccessKeyVariable))
	secretKey := strings.TrimSpace(os.Getenv(storageSecretKeyVariable))
	bucket := strings.TrimSpace(os.Getenv(storageBucketVariable))

	if endpoint == "" || accessKey == "" || secretKey == "" || bucket == "" {
		t.Skipf(
			"%s, %s, %s, and %s are not all set: skipping the object-storage integration test",
			storageEndpointVariable, storageAccessKeyVariable, storageSecretKeyVariable, storageBucketVariable,
		)
	}

	maxUploadBytes := int64(25 * 1024 * 1024)
	if value := strings.TrimSpace(os.Getenv("STORAGE_MAX_UPLOAD_BYTES")); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed <= 0 {
			t.Fatalf("STORAGE_MAX_UPLOAD_BYTES = %q, want a positive number of bytes", value)
		}
		maxUploadBytes = parsed
	}

	useSSL := false
	if value := strings.TrimSpace(os.Getenv(storageUseSSLVariable)); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			t.Fatalf("%s = %q, want true or false", storageUseSSLVariable, value)
		}
		useSSL = parsed
	}

	return config.StorageConfig{
		Endpoint:       endpoint,
		AccessKey:      accessKey,
		SecretKey:      secretKey,
		Bucket:         bucket,
		UseSSL:         useSSL,
		MaxUploadBytes: maxUploadBytes,
	}
}

// newIntegrationStore builds the store under test and makes sure its bucket exists, so the tests are safe to run in CI where it is created by the compose file or by an earlier run.
func newIntegrationStore(t *testing.T) *MinioStore {
	t.Helper()

	cfg := storageTestConfig(t)

	store, err := NewMinioStore(cfg)
	if err != nil {
		t.Fatalf("NewMinioStore() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	exists, err := store.client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		t.Fatalf("BucketExists(%q) error = %v", cfg.Bucket, err)
	}
	if !exists {
		if err := store.client.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{Region: integrationTestRegion}); err != nil {
			t.Fatalf("MakeBucket(%q) error = %v", cfg.Bucket, err)
		}
	}

	return store
}

// integrationPrefix returns a key prefix unique to this test run, so the tests never touch objects another run left behind.
func integrationPrefix() string {
	return "integration-tests/" + uuid.NewString() + "/"
}

// TestObjectStorageContractAgainstMinio holds the MinIO adapter to the same contract the unit tests run against the fake.
func TestObjectStorageContractAgainstMinio(t *testing.T) {
	store := newIntegrationStore(t)

	objectStorageContract(t, store)
}

func TestMinioStorePutGetDeleteExistsAgainstMinio(t *testing.T) {
	store := newIntegrationStore(t)
	prefix := integrationPrefix()
	ctx := context.Background()

	const contentType = "application/pdf"

	t.Run("stores and returns an object of known size", func(t *testing.T) {
		key := prefix + "known-size.pdf"
		content := []byte("%PDF-1.4 known size object")

		if err := store.Put(ctx, key, contentType, int64(len(content)), bytes.NewReader(content)); err != nil {
			t.Fatalf("Put() error = %v", err)
		}
		t.Cleanup(func() { deleteTestObject(t, store, key) })

		if got := readTestObject(t, store, key); !bytes.Equal(got, content) {
			t.Errorf("stored object = %q, want %q", got, content)
		}
	})

	t.Run("stores and returns an object of unknown size", func(t *testing.T) {
		key := prefix + "unknown-size.pdf"
		content := []byte("%PDF-1.4 unknown size object")

		if err := store.Put(ctx, key, contentType, UnknownSize, bytes.NewReader(content)); err != nil {
			t.Fatalf("Put() error = %v", err)
		}
		t.Cleanup(func() { deleteTestObject(t, store, key) })

		if got := readTestObject(t, store, key); !bytes.Equal(got, content) {
			t.Errorf("stored object = %q, want %q", got, content)
		}
	})

	t.Run("keeps the content type it was given", func(t *testing.T) {
		key := prefix + "content-type.pdf"
		content := []byte("%PDF-1.4 content type object")

		if err := store.Put(ctx, key, contentType, int64(len(content)), bytes.NewReader(content)); err != nil {
			t.Fatalf("Put() error = %v", err)
		}
		t.Cleanup(func() { deleteTestObject(t, store, key) })

		info, err := store.client.StatObject(ctx, store.bucket, key, minio.StatObjectOptions{})
		if err != nil {
			t.Fatalf("StatObject() error = %v", err)
		}
		if info.ContentType != contentType {
			t.Errorf("stored content type = %q, want %q", info.ContentType, contentType)
		}
	})

	t.Run("deletes an object that is already absent", func(t *testing.T) {
		key := prefix + "never-stored.pdf"

		if err := store.Delete(ctx, key); err != nil {
			t.Errorf("Delete() on an absent object error = %v, want idempotent success", err)
		}

		exists, err := store.Exists(ctx, key)
		if err != nil {
			t.Fatalf("Exists() error = %v", err)
		}
		if exists {
			t.Error("Exists() = true for an object that was never stored")
		}
	})
}

// TestMinioStoreStreamsAnUnknownSizeObjectInParts verifies an object larger than one part arrives without the adapter buffering it, and comes back byte for byte.
func TestMinioStoreStreamsAnUnknownSizeObjectInParts(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()

	size := store.partSize + 1024*1024
	if size > store.maxUploadBytes {
		t.Skipf(
			"the configured limit of %d bytes does not allow a stream of %d bytes, which is what needs more than one part",
			store.maxUploadBytes, size,
		)
	}

	key := integrationPrefix() + "multipart-stream.bin"
	t.Cleanup(func() { deleteTestObject(t, store, key) })

	if err := store.Put(ctx, key, "application/octet-stream", UnknownSize, newTestPattern(size)); err != nil {
		t.Fatalf("Put() of an unknown-size stream error = %v", err)
	}

	reader, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Errorf("reader.Close() error = %v", err)
		}
	}()

	hash := sha256.New()
	written, err := io.Copy(hash, reader)
	if err != nil {
		t.Fatalf("read the stored object error = %v", err)
	}
	if written != size {
		t.Errorf("stored object size = %d, want %d", written, size)
	}
	if got, want := hex.EncodeToString(hash.Sum(nil)), testPatternDigest(t, size); got != want {
		t.Errorf("stored object digest = %s, want %s", got, want)
	}
}

// TestMinioStoreAbortsAnOversizedUnknownSizeUpload verifies a stream of unknown length that overruns the configured limit is aborted and leaves no object behind.
func TestMinioStoreAbortsAnOversizedUnknownSizeUpload(t *testing.T) {
	base := newIntegrationStore(t)

	// A small limit keeps the test fast while still exercising the streaming
	// abort, because the limit is enforced while the parts are read.
	cfg := storageTestConfig(t)
	cfg.MaxUploadBytes = 64 * 1024

	store, err := NewMinioStore(cfg)
	if err != nil {
		t.Fatalf("NewMinioStore() error = %v", err)
	}
	if store.bucket != base.bucket {
		t.Fatalf("store bucket = %q, want the test bucket %q", store.bucket, base.bucket)
	}

	ctx := context.Background()
	key := integrationPrefix() + "oversized.bin"
	t.Cleanup(func() { deleteTestObject(t, store, key) })

	err = store.Put(ctx, key, "application/octet-stream", UnknownSize, newTestPattern(128*1024))
	if !errors.Is(err, ErrObjectTooLarge) {
		t.Fatalf("Put() error = %v, want ErrObjectTooLarge", err)
	}

	exists, err := store.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists() after the aborted upload error = %v", err)
	}
	if exists {
		t.Error("Exists() = true after the oversized upload was aborted")
	}
}

// TestMinioStoreAbortsAnOversizedKnownSizeUpload verifies the same guarantee for a stream that declares a length beyond the configured limit.
func TestMinioStoreAbortsAnOversizedKnownSizeUpload(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	key := integrationPrefix() + "oversized-declared.bin"

	err := store.Put(ctx, key, "application/octet-stream", store.maxUploadBytes+1, newTestPattern(8))
	if !errors.Is(err, ErrObjectTooLarge) {
		t.Fatalf("Put() error = %v, want ErrObjectTooLarge", err)
	}

	exists, err := store.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists() after the rejected upload error = %v", err)
	}
	if exists {
		t.Error("Exists() = true after the oversized upload was rejected")
	}
}

func TestMinioStorePropagatesContextCancellation(t *testing.T) {
	store := newIntegrationStore(t)
	key := integrationPrefix() + "cancelled.bin"
	t.Cleanup(func() { deleteTestObject(t, store, key) })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := store.Put(ctx, key, "application/octet-stream", 4, strings.NewReader("data")); !errors.Is(err, context.Canceled) {
		t.Errorf("Put() error = %v, want context.Canceled", err)
	}
	if err := store.Delete(ctx, key); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete() error = %v, want context.Canceled", err)
	}
	if _, err := store.Exists(ctx, key); !errors.Is(err, context.Canceled) {
		t.Errorf("Exists() error = %v, want context.Canceled", err)
	}

	reader, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get() error = %v, want a reader that fails on read", err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Errorf("reader.Close() error = %v", err)
		}
	}()
	if _, err := io.ReadAll(reader); !errors.Is(err, context.Canceled) {
		t.Errorf("ReadAll() error = %v, want context.Canceled", err)
	}
}

func TestMinioStorePropagatesContextDeadline(t *testing.T) {
	store := newIntegrationStore(t)
	key := integrationPrefix() + "deadline.bin"
	t.Cleanup(func() { deleteTestObject(t, store, key) })

	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()

	err := store.Put(ctx, key, "application/octet-stream", 4, strings.NewReader("data"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Put() error = %v, want context.DeadlineExceeded", err)
	}
}

func TestMinioStoreReportsAMissingObjectFromGet(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	key := integrationPrefix() + "missing.bin"

	exists, err := store.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists() error = %v", err)
	}
	if exists {
		t.Error("Exists() = true for an object that was never stored")
	}

	reader, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get() error = %v, want a reader that fails on read", err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Errorf("reader.Close() error = %v", err)
		}
	}()

	if _, err := io.ReadAll(reader); !errors.Is(err, ErrObjectNotFound) {
		t.Errorf("ReadAll() error = %v, want ErrObjectNotFound", err)
	}
}

// readTestObject reads the whole object stored under key.
func readTestObject(t *testing.T, store *MinioStore, key string) []byte {
	t.Helper()

	reader, err := store.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get(%q) error = %v", key, err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Errorf("reader.Close() error = %v", err)
		}
	}()

	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read %q error = %v", key, err)
	}

	return got
}

// deleteTestObject removes an object a test created and fails the test when it is still there afterwards.
func deleteTestObject(t *testing.T, store *MinioStore, key string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := store.Delete(ctx, key); err != nil {
		t.Errorf("cleanup: Delete(%q) error = %v", key, err)
		return
	}

	exists, err := store.Exists(ctx, key)
	if err != nil {
		t.Errorf("cleanup: Exists(%q) error = %v", key, err)
		return
	}
	if exists {
		t.Errorf("cleanup: object %q is still stored after it was deleted", key)
	}
}

// testPattern is a deterministic byte source used to stream a large object without holding it in memory.
type testPattern struct {
	remaining int64
	offset    int64
}

func newTestPattern(size int64) io.Reader {
	return &testPattern{remaining: size}
}

func (p *testPattern) Read(b []byte) (int, error) {
	if p.remaining <= 0 {
		return 0, io.EOF
	}

	n := int64(len(b))
	if n > p.remaining {
		n = p.remaining
	}
	for i := int64(0); i < n; i++ {
		b[i] = byte((p.offset + i) % 251)
	}
	p.offset += n
	p.remaining -= n

	return int(n), nil
}

// testPatternDigest is the digest of the pattern newTestPattern(size) produces.
func testPatternDigest(t *testing.T, size int64) string {
	t.Helper()

	hash := sha256.New()
	if _, err := io.Copy(hash, newTestPattern(size)); err != nil {
		t.Fatalf("digest the pattern error = %v", err)
	}

	return hex.EncodeToString(hash.Sum(nil))
}
