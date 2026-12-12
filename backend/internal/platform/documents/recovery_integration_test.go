package documents

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

// These tests follow the TEST_DATABASE_URL and STORAGE_* conventions: they run only when both are exported, and skip with a clear message when they are not. Every case gets its own database, so a pass only ever sees the rows it reserved.

const (
	storageEndpointVariable  = "STORAGE_ENDPOINT"
	storageAccessKeyVariable = "STORAGE_ACCESS_KEY"
	storageSecretKeyVariable = "STORAGE_SECRET_KEY"
	storageBucketVariable    = "STORAGE_BUCKET"
	storageUseSSLVariable    = "STORAGE_USE_SSL"

	// integrationBucketRegion is the region the test bucket is created in; MinIO accepts it without a bucket-location lookup.
	integrationBucketRegion = "us-east-1"

	// integrationMaxUploadBytes only has to clear the tiny objects these tests store.
	integrationMaxUploadBytes int64 = 25 * 1024 * 1024

	// integrationStaleAfter is the staleness threshold the pass under test runs with.
	integrationStaleAfter = time.Hour

	// integrationBatchSize caps one pass at the rows of the case at hand.
	integrationBatchSize = 10
)

func TestRecoverStaleUploadsRemovesTheObjectOfAStaleUpload(t *testing.T) {
	store := newIntegrationStore(t)
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()

	userID := seedUser(t, pool, "recovery-present@example.com")
	document := reserveTestDocument(t, repository, userID, "stale-present.pdf")
	storeObject(t, store, document.StorageKey)
	cleanupObject(t, store, document.StorageKey)
	ageUpload(t, pool, document.ID)

	result, err := repository.RecoverStaleUploads(ctx, store, recoveryOptions())
	if err != nil {
		t.Fatalf("RecoverStaleUploads() error = %v", err)
	}
	if result.Failed != 1 || result.RemovedObjects != 1 {
		t.Errorf("RecoverStaleUploads() = %+v, want one failed row and one removed object", result)
	}
	if upload, _, _ := documentStatuses(t, pool, document.ID); upload != "failed" {
		t.Errorf("upload status = %q, want failed", upload)
	}
	if objectStored(t, store, document.StorageKey) {
		t.Error("the object of the abandoned upload is still stored, want it deleted")
	}
}

func TestRecoverStaleUploadsMarksAStaleUploadFailedWithoutAnObject(t *testing.T) {
	store := newIntegrationStore(t)
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()

	userID := seedUser(t, pool, "recovery-absent@example.com")
	document := reserveTestDocument(t, repository, userID, "stale-absent.pdf")
	ageUpload(t, pool, document.ID)

	result, err := repository.RecoverStaleUploads(ctx, store, recoveryOptions())
	if err != nil {
		t.Fatalf("RecoverStaleUploads() error = %v", err)
	}
	if result.Failed != 1 || result.RemovedObjects != 0 {
		t.Errorf("RecoverStaleUploads() = %+v, want one failed row and no removed object", result)
	}
	if upload, _, _ := documentStatuses(t, pool, document.ID); upload != "failed" {
		t.Errorf("upload status = %q, want failed", upload)
	}
}

func TestRecoverStaleUploadsLeavesAnUploadThatIsNotStaleYet(t *testing.T) {
	store := newIntegrationStore(t)
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()

	userID := seedUser(t, pool, "recovery-fresh@example.com")
	document := reserveTestDocument(t, repository, userID, "fresh.pdf")
	storeObject(t, store, document.StorageKey)
	cleanupObject(t, store, document.StorageKey)

	result, err := repository.RecoverStaleUploads(ctx, store, RecoveryOptions{StaleAfter: 24 * time.Hour, BatchSize: integrationBatchSize})
	if err != nil {
		t.Fatalf("RecoverStaleUploads() error = %v", err)
	}
	if result.Failed != 0 || result.RemovedObjects != 0 {
		t.Errorf("RecoverStaleUploads() = %+v, want an untouched in-flight upload", result)
	}
	if upload, _, _ := documentStatuses(t, pool, document.ID); upload != "uploading" {
		t.Errorf("upload status = %q, want uploading", upload)
	}
	if !objectStored(t, store, document.StorageKey) {
		t.Error("the object of the in-flight upload was deleted, want it kept")
	}
}

func TestRecoverStaleUploadsStopsAtTheBatchSize(t *testing.T) {
	store := newIntegrationStore(t)
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()

	userID := seedUser(t, pool, "recovery-batch@example.com")
	var keys []string
	var ids []uuid.UUID
	for _, filename := range []string{"batch-one.pdf", "batch-two.pdf", "batch-three.pdf"} {
		document := reserveTestDocument(t, repository, userID, filename)
		storeObject(t, store, document.StorageKey)
		cleanupObject(t, store, document.StorageKey)
		ageUpload(t, pool, document.ID)
		keys = append(keys, document.StorageKey)
		ids = append(ids, document.ID)
	}

	result, err := repository.RecoverStaleUploads(ctx, store, RecoveryOptions{StaleAfter: integrationStaleAfter, BatchSize: 1})
	if err != nil {
		t.Fatalf("RecoverStaleUploads() error = %v", err)
	}
	if result.Failed != 1 || result.RemovedObjects != 1 {
		t.Errorf("RecoverStaleUploads() = %+v, want one row and one object for a batch of one", result)
	}

	stored := 0
	for _, key := range keys {
		if objectStored(t, store, key) {
			stored++
		}
	}
	if stored != len(keys)-1 {
		t.Errorf("stored objects = %d, want %d after one abandoned upload", stored, len(keys)-1)
	}

	failed := 0
	for _, id := range ids {
		if upload, _, _ := documentStatuses(t, pool, id); upload == "failed" {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("failed rows = %d, want 1 for a batch of one", failed)
	}
}

func TestRecoverStaleUploadsLeavesUploadsThatLeftTheUploadingState(t *testing.T) {
	store := newIntegrationStore(t)
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()

	userID := seedUser(t, pool, "recovery-settled@example.com")
	uploaded := reserveTestDocument(t, repository, userID, "settled-uploaded.pdf")
	failed := reserveTestDocument(t, repository, userID, "settled-failed.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, uploaded.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkFailed(ctx, userID, failed.ID); err != nil {
		t.Fatalf("MarkFailed() error = %v", err)
	}
	ageUpload(t, pool, uploaded.ID)
	ageUpload(t, pool, failed.ID)

	result, err := repository.RecoverStaleUploads(ctx, store, recoveryOptions())
	if err != nil {
		t.Fatalf("RecoverStaleUploads() error = %v", err)
	}
	if result.Failed != 0 || result.RemovedObjects != 0 {
		t.Errorf("RecoverStaleUploads() = %+v, want settled documents untouched", result)
	}
	if upload, _, _ := documentStatuses(t, pool, uploaded.ID); upload != "uploaded" {
		t.Errorf("uploaded document status = %q, want it kept", upload)
	}
	if upload, _, _ := documentStatuses(t, pool, failed.ID); upload != "failed" {
		t.Errorf("failed document status = %q, want it kept", upload)
	}
}

func TestRecoverStaleUploadsLeavesADocumentUnderDeletion(t *testing.T) {
	store := newIntegrationStore(t)
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()

	userID := seedUser(t, pool, "recovery-deleting@example.com")
	document := reserveTestDocument(t, repository, userID, "deleting.pdf")
	storeObject(t, store, document.StorageKey)
	cleanupObject(t, store, document.StorageKey)
	ageUpload(t, pool, document.ID)
	markDeleting(t, pool, document.ID)

	result, err := repository.RecoverStaleUploads(ctx, store, recoveryOptions())
	if err != nil {
		t.Fatalf("RecoverStaleUploads() error = %v", err)
	}
	if result.Failed != 0 || result.RemovedObjects != 0 {
		t.Errorf("RecoverStaleUploads() = %+v, want a document under deletion untouched", result)
	}
	if upload, _, _ := documentStatuses(t, pool, document.ID); upload != "uploading" {
		t.Errorf("upload status = %q, want it left uploading while the document is deleting", upload)
	}
	if !objectStored(t, store, document.StorageKey) {
		t.Error("the object of a document under deletion was deleted, want it kept for the cleanup job")
	}
}

func TestRecoverStaleUploadsRejectsAPassWithoutABound(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()

	userID := seedUser(t, pool, "recovery-unbounded@example.com")
	document := reserveTestDocument(t, repository, userID, "unbounded.pdf")
	ageUpload(t, pool, document.ID)

	unbounded := []RecoveryOptions{
		{},
		{StaleAfter: integrationStaleAfter},
		{BatchSize: integrationBatchSize},
	}
	for _, opts := range unbounded {
		if _, err := repository.RecoverStaleUploads(ctx, newFakeStore(), opts); err == nil {
			t.Errorf("RecoverStaleUploads(%+v) error = nil, want the missing bound rejected", opts)
		}
	}
	if upload, _, _ := documentStatuses(t, pool, document.ID); upload != "uploading" {
		t.Errorf("upload status = %q, want it left uploading by the rejected passes", upload)
	}
}

// recoveryOptions builds the bounds of a pass that abandons every aged upload in the test database.
func recoveryOptions() RecoveryOptions {
	return RecoveryOptions{StaleAfter: integrationStaleAfter, BatchSize: integrationBatchSize}
}

// newIntegrationStore builds the object store the recovery pass confirms objects against, and skips the test when the storage environment is not exported.
func newIntegrationStore(t *testing.T) *storage.MinioStore {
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

	cfg := config.StorageConfig{
		Endpoint:       endpoint,
		AccessKey:      accessKey,
		SecretKey:      secretKey,
		Bucket:         bucket,
		UseSSL:         parseStorageBool(t, storageUseSSLVariable),
		MaxUploadBytes: integrationMaxUploadBytes,
	}

	store, err := storage.NewMinioStore(cfg)
	if err != nil {
		t.Fatalf("NewMinioStore() error = %v", err)
	}

	ensureBucket(t, cfg)

	return store
}

// ensureBucket creates the configured bucket when it is absent, so the test can run against a fresh MinIO instance.
func ensureBucket(t *testing.T, cfg config.StorageConfig) {
	t.Helper()

	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.UseSSL,
	})
	if err != nil {
		t.Fatalf("minio.New() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		t.Fatalf("BucketExists(%q) error = %v", cfg.Bucket, err)
	}
	if exists {
		return
	}
	if err := client.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{Region: integrationBucketRegion}); err != nil {
		t.Fatalf("MakeBucket(%q) error = %v", cfg.Bucket, err)
	}
}

// parseStorageBool reads a boolean storage variable, defaulting to false.
func parseStorageBool(t *testing.T, variable string) bool {
	t.Helper()

	value := strings.TrimSpace(os.Getenv(variable))
	if value == "" {
		return false
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		t.Fatalf("%s = %q, want true or false", variable, value)
	}

	return parsed
}

// storeObject puts the object an abandoned upload left behind.
func storeObject(t *testing.T, store *storage.MinioStore, key string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	content := []byte("%PDF-1.4 abandoned upload")
	if err := store.Put(ctx, key, "application/pdf", int64(len(content)), bytes.NewReader(content)); err != nil {
		t.Fatalf("Put(%q) error = %v", key, err)
	}
}

// cleanupObject removes an object a test created, whether or not the pass under test deleted it already.
func cleanupObject(t *testing.T, store *storage.MinioStore, key string) {
	t.Helper()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := store.Delete(ctx, key); err != nil {
			t.Errorf("cleanup: Delete(%q) error = %v", key, err)
		}
	})
}

// objectStored reports whether the store still holds the object under key.
func objectStored(t *testing.T, store *storage.MinioStore, key string) bool {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	exists, err := store.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists(%q) error = %v", key, err)
	}

	return exists
}

// markDeleting moves a row into the deletion lifecycle the way a deletion request does, without touching its status columns.
func markDeleting(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"UPDATE documents SET deletion_status = 'deleting' WHERE id = $1",
		documentID,
	); err != nil {
		t.Fatalf("mark document %s deleting error = %v", documentID, err)
	}
}

// ageUpload moves a reserved row into the past, so a pass with an hour of tolerance still abandons it.
func ageUpload(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"UPDATE documents SET created_at = created_at - interval '2 hours' WHERE id = $1",
		documentID,
	); err != nil {
		t.Fatalf("age document %s error = %v", documentID, err)
	}
}
