package http

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/validation"
)

// These tests run only when TEST_DATABASE_URL and the STORAGE_* variables are exported, skipping a run against a shared database otherwise.

const (
	// integrationMaxUploadBytes is the limit the endpoint under test enforces, small enough that the oversized case streams only a little past it.
	integrationMaxUploadBytes int64 = 1 << 20

	// integrationOversizeBytes is how far past the limit the oversized upload reaches.
	integrationOversizeBytes = 8 << 10

	// integrationBucketRegion is the region the test bucket is created in; MinIO accepts it without a bucket-location lookup.
	integrationBucketRegion = "us-east-1"
)

func TestUploadEndpointStoresEverySupportedType(t *testing.T) {
	uploads := []struct {
		filename string
		content  []byte
	}{
		{filename: "report.pdf", content: pdfUpload()},
		{filename: "report.docx", content: ooxmlUpload(t, validation.ExtensionDOCX)},
		{filename: "report.xlsx", content: ooxmlUpload(t, validation.ExtensionXLSX)},
		{filename: "report.pptx", content: ooxmlUpload(t, validation.ExtensionPPTX)},
		{filename: "report.txt", content: []byte("A plain text report of the first quarter.\n")},
	}

	for _, upload := range uploads {
		t.Run(upload.filename, func(t *testing.T) {
			engine, pool, store := newDocumentTestEngine(t, nil)

			cookie, token := documentTestSession(t, engine)
			recorder := serveDocumentUpload(t, engine, cookie, token, upload.filename, upload.content)
			if recorder.Code != http.StatusCreated {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
			}

			var created documentView
			decodeRegistrationResponse(t, recorder.Body, &created)
			if created.UploadStatus != "uploaded" {
				t.Errorf("upload status = %q, want uploaded", created.UploadStatus)
			}
			if created.FileSizeBytes != int64(len(upload.content)) {
				t.Errorf("file size = %d, want the measured %d", created.FileSizeBytes, len(upload.content))
			}
			sum := sha256.Sum256(upload.content)
			if created.SHA256 != hex.EncodeToString(sum[:]) {
				t.Errorf("sha256 = %q, want the digest of the stored bytes", created.SHA256)
			}

			row := documentRowByID(t, pool, mustParseUUID(t, created.ID))
			if row.uploadStatus != "uploaded" || row.processingStatus != "pending" || row.deletionStatus != "active" {
				t.Errorf("stored lifecycles = (%q, %q, %q), want (uploaded, pending, active)",
					row.uploadStatus, row.processingStatus, row.deletionStatus)
			}
			if wantKey := "users/" + row.userID + "/" + created.ID; row.storageKey != wantKey {
				t.Errorf("storage key = %q, want the opaque %q", row.storageKey, wantKey)
			}
			if row.digest != created.SHA256 || row.sizeBytes != created.FileSizeBytes {
				t.Errorf("stored digest and size = (%q, %d), want (%q, %d)",
					row.digest, row.sizeBytes, created.SHA256, created.FileSizeBytes)
			}

			cleanupDocumentObject(t, store, row.storageKey)
			if !objectStored(t, store, row.storageKey) {
				t.Fatalf("the object of %s is not stored", created.ID)
			}
			if storedContent := readObject(t, store, row.storageKey); !bytes.Equal(storedContent, upload.content) {
				t.Errorf("stored object holds %d bytes, want the %d uploaded ones",
					len(storedContent), len(upload.content))
			}

			// The bucket is private, so the object is reachable only through the storage credentials.
			assertNotPubliclyReadable(t, documentStorageConfig(t), row.storageKey)
		})
	}
}

func TestUploadEndpointRejectsAnOversizedStream(t *testing.T) {
	oversized := pdfUploadOfSize(t, int(integrationMaxUploadBytes)+integrationOversizeBytes)

	tests := []struct {
		name          string
		contentLength bool
	}{
		{name: "with a declared length", contentLength: true},
		{name: "without a declared length", contentLength: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, pool, store := newDocumentTestEngine(t, nil)

			cookie, token := documentTestSession(t, engine)
			request := serveDocumentUploadRequest(t, cookie, token, "too-large.pdf", oversized)
			if !test.contentLength {
				request = withoutContentLength(request)
			}
			recorder := serveRequest(engine, request)

			if recorder.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusRequestEntityTooLarge, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"upload exceeds the size limit"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}

			// The row is failed, not uploaded, so it cannot imply a stored file.
			rows := documentRows(t, pool)
			if len(rows) != 1 {
				t.Fatalf("document rows = %d, want the one the rejected upload reserved", len(rows))
			}
			if rows[0].uploadStatus != "failed" {
				t.Errorf("upload status = %q, want failed", rows[0].uploadStatus)
			}
			if objectStored(t, store, rows[0].storageKey) {
				t.Errorf("an object is stored under %q, want the aborted upload to leave none", rows[0].storageKey)
			}
		})
	}
}

func TestUploadEndpointRejectsContentTheExtensionDoesNotPromise(t *testing.T) {
	engine, pool, _ := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	// A PNG carries its own signature, so the content-derived type disagrees with the .pdf extension.
	spoofed := append([]byte("\x89PNG\r\n\x1a\n"), []byte("\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")...)
	recorder := serveDocumentUpload(t, engine, cookie, token, "screenshot.pdf", spoofed)

	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnprocessableEntity, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"invalid upload content"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	if rows := documentRows(t, pool); len(rows) != 0 {
		t.Errorf("document rows = %d, want none for an upload rejected before the reservation", len(rows))
	}
}

func TestUploadEndpointDeletesTheObjectOfAnInvalidPackage(t *testing.T) {
	engine, pool, store := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	// A ZIP archive passes the pre-upload checks, so only the stored check finds it is no OOXML package.
	notAPackage := zipUpload(t, zipEntry{name: "notes.txt", body: []byte("an archive without the package part")})
	recorder := serveDocumentUpload(t, engine, cookie, token, "broken.docx", notAPackage)

	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnprocessableEntity, recorder.Body.String())
	}

	rows := documentRows(t, pool)
	if len(rows) != 1 {
		t.Fatalf("document rows = %d, want the one the upload reserved", len(rows))
	}
	if rows[0].uploadStatus != "failed" {
		t.Errorf("upload status = %q, want failed", rows[0].uploadStatus)
	}
	if objectStored(t, store, rows[0].storageKey) {
		t.Errorf("an object is stored under %q, want the rejected upload's object deleted", rows[0].storageKey)
	}
}

func TestUploadEndpointGivesDuplicateUploadsTheirOwnIdentity(t *testing.T) {
	engine, pool, store := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	first := serveDocumentUpload(t, engine, cookie, token, "duplicate.pdf", pdfUpload())
	second := serveDocumentUpload(t, engine, cookie, token, "duplicate.pdf", pdfUpload())
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("statuses = (%d, %d), want both %d, bodies = (%s, %s)",
			first.Code, second.Code, http.StatusCreated, first.Body.String(), second.Body.String())
	}

	var firstDocument, secondDocument documentView
	decodeRegistrationResponse(t, first.Body, &firstDocument)
	decodeRegistrationResponse(t, second.Body, &secondDocument)
	if firstDocument.ID == secondDocument.ID {
		t.Errorf("document ids = (%s, %s), want distinct ones", firstDocument.ID, secondDocument.ID)
	}
	if firstDocument.SHA256 != secondDocument.SHA256 {
		t.Error("the same bytes must hash to the same digest")
	}

	rows := documentRows(t, pool)
	if len(rows) != 2 {
		t.Fatalf("document rows = %d, want 2", len(rows))
	}
	if rows[0].storageKey == rows[1].storageKey {
		t.Errorf("storage keys = (%q, %q), want distinct ones", rows[0].storageKey, rows[1].storageKey)
	}
	for _, row := range rows {
		cleanupDocumentObject(t, store, row.storageKey)
		if !objectStored(t, store, row.storageKey) {
			t.Errorf("the object of %s is not stored, want both duplicates kept privately", row.storageKey)
		}
	}
}

func TestUploadEndpointHidesAnotherUsersDocument(t *testing.T) {
	engine, pool, store := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	uploaded := serveDocumentUpload(t, engine, cookie, token, "report.pdf", pdfUpload())
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload status = %d, want %d, body = %s", uploaded.Code, http.StatusCreated, uploaded.Body.String())
	}
	var created documentView
	decodeRegistrationResponse(t, uploaded.Body, &created)
	cleanupDocumentObject(t, store, documentRowByID(t, pool, mustParseUUID(t, created.ID)).storageKey)

	ownerRead := serveDocumentRead(t, engine, cookie, created.ID)
	if ownerRead.Code != http.StatusOK {
		t.Fatalf("owner read status = %d, want %d, body = %s", ownerRead.Code, http.StatusOK, ownerRead.Body.String())
	}
	var readBack documentView
	decodeRegistrationResponse(t, ownerRead.Body, &readBack)
	if readBack.ID != created.ID || readBack.UploadStatus != "uploaded" {
		t.Errorf("document = %+v, want the stored one", readBack)
	}

	otherCookie, _ := documentTestSession(t, engine)
	crossUser := serveDocumentRead(t, engine, otherCookie, created.ID)
	if crossUser.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d for another user's document, body = %s",
			crossUser.Code, http.StatusNotFound, crossUser.Body.String())
	}
	if got, want := crossUser.Body.String(), `{"error":"document not found"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestUploadEndpointRequiresAuthenticationAndTheAPIVersion(t *testing.T) {
	t.Run("an unauthenticated upload", func(t *testing.T) {
		engine, _, _ := newDocumentTestEngine(t, nil)

		recorder := serveDocumentUpload(t, engine, nil, "", "report.pdf", pdfUpload())
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnauthorized, recorder.Body.String())
		}
		if got, want := recorder.Body.String(), `{"error":"authentication required"}`; got != want {
			t.Errorf("body = %s, want %s", got, want)
		}
	})

	t.Run("an upload without the synchronizer token", func(t *testing.T) {
		engine, _, _ := newDocumentTestEngine(t, nil)

		cookie, token := documentTestSession(t, engine)
		request := serveDocumentUploadRequest(t, cookie, token, "report.pdf", pdfUpload())
		request.Header.Del(csrfTokenHeader)
		recorder := serveRequest(engine, request)

		if recorder.Code != http.StatusForbidden {
			t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusForbidden, recorder.Body.String())
		}
		assertGenericRejection(t, recorder)
	})

	t.Run("an unversioned request", func(t *testing.T) {
		engine, _, _ := newDocumentTestEngine(t, nil)

		cookie, token := documentTestSession(t, engine)
		request := serveDocumentUploadRequest(t, cookie, token, "report.pdf", pdfUpload())
		request.Header.Del(apiVersionHeader)
		recorder := serveRequest(engine, request)

		if recorder.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
		}
	})
}

func TestUploadEndpointMarksTheDocumentFailedWhenStorageFails(t *testing.T) {
	// The write is made to fail, which is an induced object-store outage.
	store := newDocumentIntegrationStore(t)
	engine, pool, _ := newDocumentTestEngine(t, failingStore{ObjectStorage: store})

	cookie, token := documentTestSession(t, engine)
	recorder := serveDocumentUpload(t, engine, cookie, token, "report.pdf", pdfUpload())

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"internal server error"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}

	rows := documentRows(t, pool)
	if len(rows) != 1 {
		t.Fatalf("document rows = %d, want the one the failed upload reserved", len(rows))
	}
	if rows[0].uploadStatus != "failed" {
		t.Errorf("upload status = %q, want failed", rows[0].uploadStatus)
	}
	if objectStored(t, store, rows[0].storageKey) {
		t.Errorf("an object is stored under %q, want none after the failed write", rows[0].storageKey)
	}
}

// newDocumentTestEngine builds the engine under test over a migrated test database, with the document routes mounted on the store the case supplies or on the configured one.
func newDocumentTestEngine(t *testing.T, store storage.ObjectStorage) (*gin.Engine, *pgxpool.Pool, *storage.MinioStore) {
	t.Helper()

	if store == nil {
		store = newDocumentIntegrationStore(t)
	}
	configured := newDocumentIntegrationStore(t)

	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatalf("pgxpool.New() error = %v", err)
	}
	t.Cleanup(pool.Close)

	applyRegistrationMigrations(t, pool)

	if _, err := pool.Exec(context.Background(), "TRUNCATE users, sessions CASCADE"); err != nil {
		t.Fatalf("truncate tables error = %v", err)
	}

	authenticator, err := auth.New(config.AuthConfig{
		Secret:  registrationTestSecret,
		BaseURL: testAuthBaseURL,
	}, pool)
	if err != nil {
		t.Fatalf("auth.New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := authenticator.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	repository, err := documents.NewRepository(pool)
	if err != nil {
		t.Fatalf("documents.NewRepository() error = %v", err)
	}

	jobRepository, err := jobs.NewRepository(pool, integrationJobOptions())
	if err != nil {
		t.Fatalf("jobs.NewRepository() error = %v", err)
	}

	cfg := testConfig(t)
	cfg.Storage = config.StorageConfig{MaxUploadBytes: integrationMaxUploadBytes}

	return newEngine(cfg, testLogger(t), func(ctx context.Context) error { return nil }, authenticator, repository, jobRepository, store), pool, configured
}

// integrationJobOptions carries the specification defaults the enqueue writes onto a job, so the rows a test reads back name the attempt bound production uses.
func integrationJobOptions() jobs.Options {
	return jobs.Options{
		MaxAttempts:      3,
		LeaseDuration:    2 * time.Minute,
		FirstRetryDelay:  30 * time.Second,
		SecondRetryDelay: 2 * time.Minute,
	}
}

// documentTestSession registers an account and returns its session cookie with the synchronizer token a state-changing request carries.
func documentTestSession(t *testing.T, engine *gin.Engine) (*http.Cookie, string) {
	t.Helper()

	_, cookie := registerAndLogin(t, engine, "upload."+uuid.NewString()+"@example.com")
	token := csrfToken(t, engine, cookie)

	return cookie, token
}

// serveDocumentUpload serves a multipart upload the way an authenticated browser client does.
func serveDocumentUpload(t *testing.T, engine *gin.Engine, cookie *http.Cookie, token, filename string, content []byte) *httptest.ResponseRecorder {
	t.Helper()

	return serveRequest(engine, serveDocumentUploadRequest(t, cookie, token, filename, content))
}

// serveDocumentUploadRequest builds a multipart upload request carrying the session, the API version and the synchronizer token.
func serveDocumentUploadRequest(t *testing.T, cookie *http.Cookie, token, filename string, content []byte) *http.Request {
	t.Helper()

	request := uploadRequest(t, filename, content)
	if cookie != nil {
		request.AddCookie(cookie)
		request.Header.Set(csrfTokenHeader, token)
	}
	request.Header.Set(apiVersionHeader, supportedAPIVersion)

	return request
}

// serveDocumentRead reads one document for the session that asked for it.
func serveDocumentRead(t *testing.T, engine *gin.Engine, cookie *http.Cookie, documentID string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/documents/"+documentID, nil)
	request.AddCookie(cookie)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(recorder, request)

	return recorder
}

// documentRow is one stored documents row, read straight from the table so the assertions do not depend on the repository's own queries.
type documentRow struct {
	id               uuid.UUID
	userID           string
	storageKey       string
	originalFilename string
	mimeType         string
	extension        string
	sizeBytes        int64
	digest           string
	uploadStatus     string
	processingStatus string
	deletionStatus   string
}

// documentRows reads every stored document row.
func documentRows(t *testing.T, pool *pgxpool.Pool) []documentRow {
	t.Helper()

	rows, err := pool.Query(context.Background(), `SELECT id, user_id, storage_key, original_filename,
		mime_type, file_extension, file_size_bytes, sha256, upload_status, processing_status, deletion_status
		FROM documents`)
	if err != nil {
		t.Fatalf("query documents error = %v", err)
	}
	defer rows.Close()

	var stored []documentRow
	for rows.Next() {
		var row documentRow
		if err := rows.Scan(&row.id, &row.userID, &row.storageKey, &row.originalFilename,
			&row.mimeType, &row.extension, &row.sizeBytes, &row.digest,
			&row.uploadStatus, &row.processingStatus, &row.deletionStatus); err != nil {
			t.Fatalf("scan document row error = %v", err)
		}
		stored = append(stored, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read document rows error = %v", err)
	}

	return stored
}

// documentRowByID reads the stored document row with the id.
func documentRowByID(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) documentRow {
	t.Helper()

	for _, row := range documentRows(t, pool) {
		if row.id == documentID {
			return row
		}
	}
	t.Fatalf("document %s has no row", documentID)

	return documentRow{}
}

// documentStorageConfig reads the storage configuration the endpoint under test runs with.
func documentStorageConfig(t *testing.T) config.StorageConfig {
	t.Helper()

	cfg := documentStoreConfiguration(t)
	cfg.MaxUploadBytes = integrationMaxUploadBytes

	return cfg
}

// newDocumentIntegrationStore builds the object store the endpoint writes to, and skips the test when the storage environment is not exported.
func newDocumentIntegrationStore(t *testing.T) *storage.MinioStore {
	t.Helper()

	store, err := storage.NewMinioStore(documentStoreConfiguration(t))
	if err != nil {
		t.Fatalf("NewMinioStore() error = %v", err)
	}

	ensureDocumentBucket(t, documentStoreConfiguration(t))

	return store
}

// documentStoreConfiguration reads the storage environment and skips the test when it is incomplete.
func documentStoreConfiguration(t *testing.T) config.StorageConfig {
	t.Helper()

	endpoint := strings.TrimSpace(os.Getenv("STORAGE_ENDPOINT"))
	accessKey := strings.TrimSpace(os.Getenv("STORAGE_ACCESS_KEY"))
	secretKey := strings.TrimSpace(os.Getenv("STORAGE_SECRET_KEY"))
	bucket := strings.TrimSpace(os.Getenv("STORAGE_BUCKET"))

	if endpoint == "" || accessKey == "" || secretKey == "" || bucket == "" {
		t.Skipf(
			"%s, %s, %s, and %s are not all set: skipping the object-storage integration test",
			"STORAGE_ENDPOINT", "STORAGE_ACCESS_KEY", "STORAGE_SECRET_KEY", "STORAGE_BUCKET",
		)
	}

	useSSL := false
	if value := strings.TrimSpace(os.Getenv("STORAGE_USE_SSL")); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			t.Fatalf("STORAGE_USE_SSL = %q, want true or false", value)
		}
		useSSL = parsed
	}

	return config.StorageConfig{
		Endpoint:       endpoint,
		AccessKey:      accessKey,
		SecretKey:      secretKey,
		Bucket:         bucket,
		UseSSL:         useSSL,
		MaxUploadBytes: integrationMaxUploadBytes,
	}
}

// ensureDocumentBucket creates the configured bucket when it is absent, so the test can run against a fresh MinIO instance.
func ensureDocumentBucket(t *testing.T, cfg config.StorageConfig) {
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

// cleanupDocumentObject removes an object an integration test stored.
func cleanupDocumentObject(t *testing.T, store storage.ObjectStorage, key string) {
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
func objectStored(t *testing.T, store storage.ObjectStorage, key string) bool {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	exists, err := store.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists(%q) error = %v", key, err)
	}

	return exists
}

// readObject reads the whole stored object, which a tiny upload lets a test compare byte for byte.
func readObject(t *testing.T, store storage.ObjectStorage, key string) []byte {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	reader, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get(%q) error = %v", key, err)
	}
	// The read below reports a failure, so a close failure cannot change the test outcome.
	defer func() { _ = reader.Close() }()

	content, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read object %q error = %v", key, err)
	}

	return content
}

// assertNotPubliclyReadable requests the stored object without credentials, which a private bucket refuses.
func assertNotPubliclyReadable(t *testing.T, cfg config.StorageConfig, key string) {
	t.Helper()

	if cfg.UseSSL {
		t.Skip("STORAGE_USE_SSL is set: the anonymous read needs the plain endpoint")
	}

	url := "http://" + cfg.Endpoint + "/" + cfg.Bucket + "/" + key
	client := &http.Client{Timeout: 10 * time.Second}

	response, err := client.Get(url)
	if err != nil {
		t.Fatalf("anonymous GET of the stored object error = %v", err)
	}
	// The status assertion below needs only the response head, so a body close failure cannot change the test outcome.
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusOK {
		t.Errorf("anonymous GET of %q answered 200, want the private bucket to refuse it", url)
	}
}

// failingStore is an ObjectStorage whose writes fail, so a test can induce an object-store outage.
type failingStore struct {
	storage.ObjectStorage
}

func (failingStore) Put(context.Context, string, string, int64, io.Reader) error {
	return errors.New("the object store refused the write")
}

// mustParseUUID parses a uuid a response carried.
func mustParseUUID(t *testing.T, value string) uuid.UUID {
	t.Helper()

	parsed, err := uuid.Parse(value)
	if err != nil {
		t.Fatalf("uuid.Parse(%q) error = %v", value, err)
	}

	return parsed
}

func TestUploadEndpointQueuesAJobForAPDFUploadOnly(t *testing.T) {
	uploads := []struct {
		filename string
		content  []byte
	}{
		{filename: "report.pdf", content: pdfUpload()},
		{filename: "report.docx", content: ooxmlUpload(t, validation.ExtensionDOCX)},
		{filename: "report.xlsx", content: ooxmlUpload(t, validation.ExtensionXLSX)},
		{filename: "report.pptx", content: ooxmlUpload(t, validation.ExtensionPPTX)},
		{filename: "report.txt", content: []byte("A plain text report of the first quarter.\n")},
	}

	for _, upload := range uploads {
		t.Run(upload.filename, func(t *testing.T) {
			engine, pool, store := newDocumentTestEngine(t, nil)

			cookie, token := documentTestSession(t, engine)
			recorder := serveDocumentUpload(t, engine, cookie, token, upload.filename, upload.content)
			if recorder.Code != http.StatusCreated {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
			}

			var created documentView
			decodeRegistrationResponse(t, recorder.Body, &created)
			row := documentRowByID(t, pool, mustParseUUID(t, created.ID))
			cleanupDocumentObject(t, store, row.storageKey)

			stored := documentJobRows(t, pool)
			// Only the PDF has an extractor, so the job exists exactly once and only for it.
			wantQueued := row.extension == validation.ExtensionPDF
			if wantQueued && len(stored) != 1 {
				t.Fatalf("processing job rows = %d, want exactly one queued job for a PDF upload", len(stored))
			}
			if !wantQueued && len(stored) != 0 {
				t.Fatalf("processing job rows = %d, want none for a %q upload", len(stored), row.extension)
			}
			if !wantQueued {
				return
			}

			job := stored[0]
			if job.documentID != row.id {
				t.Errorf("job document id = %s, want %s", job.documentID, row.id)
			}
			if job.status != "queued" {
				t.Errorf("job status = %q, want queued", job.status)
			}
			if job.attempts != 0 || job.maxAttempts != integrationJobOptions().MaxAttempts {
				t.Errorf("job attempts = (%d of %d), want (0 of %d)",
					job.attempts, job.maxAttempts, integrationJobOptions().MaxAttempts)
			}
			if job.leaseToken != nil || job.leaseExpiresAt != nil {
				t.Errorf("job lease = (%v, %v), want it unleased while queued", job.leaseToken, job.leaseExpiresAt)
			}
		})
	}
}

// documentJob is one stored processing_jobs row, read straight from the table so the assertions do not depend on the repository's own queries.
type documentJob struct {
	documentID     uuid.UUID
	status         string
	attempts       int
	maxAttempts    int
	leaseToken     *uuid.UUID
	leaseExpiresAt *time.Time
}

// documentJobRows reads every stored processing job row.
func documentJobRows(t *testing.T, pool *pgxpool.Pool) []documentJob {
	t.Helper()

	rows, err := pool.Query(context.Background(), `SELECT document_id, status, attempts, max_attempts, lease_token, lease_expires_at
		FROM processing_jobs`)
	if err != nil {
		t.Fatalf("query processing jobs error = %v", err)
	}
	defer rows.Close()

	var stored []documentJob
	for rows.Next() {
		var job documentJob
		if err := rows.Scan(&job.documentID, &job.status, &job.attempts, &job.maxAttempts, &job.leaseToken, &job.leaseExpiresAt); err != nil {
			t.Fatalf("scan processing job row error = %v", err)
		}
		stored = append(stored, job)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read processing job rows error = %v", err)
	}

	return stored
}
