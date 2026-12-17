package http

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/validation"
)

// unitMaxUploadBytes is the size limit the unit-test engine enforces; the fixtures stay well below it and the oversized case crosses it.
const unitMaxUploadBytes int64 = 32 * 1024

var (
	// documentRowKey is the object key the retry tests delete, standing in for the opaque key of a reserved row.
	documentRowKey = "users/" + uploadTestUser.String() + "/11111111-1111-1111-1111-111111111111"

	// uploadTestUser is the identity the routes are seeded with, standing in for the user requireAuth would have established.
	uploadTestUser = uuid.New()
)

func TestCreateDocumentStoresEverySupportedType(t *testing.T) {
	uploads := map[string][]byte{
		"quarterly-report.pdf":  pdfUpload(),
		"quarterly-report.docx": ooxmlUpload(t, validation.ExtensionDOCX),
		"quarterly-report.xlsx": ooxmlUpload(t, validation.ExtensionXLSX),
		"quarterly-report.pptx": ooxmlUpload(t, validation.ExtensionPPTX),
		"quarterly-report.txt":  []byte("Quarterly report of the first quarter.\nSecond line of notes.\n"),
	}

	for filename, content := range uploads {
		t.Run(filename, func(t *testing.T) {
			engine, repository, _, store := newUploadTestEngine(t)

			recorder := serveUpload(t, engine, uploadRequest(t, filename, content))
			if recorder.Code != http.StatusCreated {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
			}

			var created documentView
			decodeRegistrationResponse(t, recorder.Body, &created)
			documentID, err := uuid.Parse(created.ID)
			if err != nil {
				t.Fatalf("id = %q, want a server-generated uuid", created.ID)
			}
			if created.UploadStatus != "uploaded" || created.ProcessingStatus != "pending" || created.DeletionStatus != "active" {
				t.Errorf("lifecycles = (%q, %q, %q), want (uploaded, pending, active)",
					created.UploadStatus, created.ProcessingStatus, created.DeletionStatus)
			}
			if created.FileExtension != strings.ToLower(extensionOf(filename)) {
				t.Errorf("extension = %q, want %q", created.FileExtension, strings.ToLower(extensionOf(filename)))
			}
			if created.OriginalFilename != filename {
				t.Errorf("original filename = %q, want %q", created.OriginalFilename, filename)
			}
			if created.FileSizeBytes != int64(len(content)) {
				t.Errorf("file size = %d, want the measured %d", created.FileSizeBytes, len(content))
			}
			sum := sha256.Sum256(content)
			if created.SHA256 != hex.EncodeToString(sum[:]) {
				t.Errorf("sha256 = %q, want the digest of the stored bytes", created.SHA256)
			}
			if created.MIMEType == "" {
				t.Error("mime type is empty")
			}

			stored, ok := repository.documents[documentID]
			if !ok {
				t.Fatalf("document %s has no row", documentID)
			}
			wantKey := "users/" + uploadTestUser.String() + "/" + documentID.String()
			if stored.StorageKey != wantKey {
				t.Errorf("storage key = %q, want the opaque %q", stored.StorageKey, wantKey)
			}
			if len(store.objects[stored.StorageKey]) != len(content) {
				t.Errorf("stored object holds %d bytes, want %d", len(store.objects[stored.StorageKey]), len(content))
			}
		})
	}
}

// TestCreateDocumentQueuesAProcessingJobForAPDFUploadOnly checks the enqueue rule against the stored extension, so the rule cannot drift from what the upload actually wrote.
func TestCreateDocumentQueuesAProcessingJobForAPDFUploadOnly(t *testing.T) {
	uploads := map[string][]byte{
		"quarterly-report.pdf":  pdfUpload(),
		"quarterly-report.docx": ooxmlUpload(t, validation.ExtensionDOCX),
		"quarterly-report.xlsx": ooxmlUpload(t, validation.ExtensionXLSX),
		"quarterly-report.pptx": ooxmlUpload(t, validation.ExtensionPPTX),
		"quarterly-report.txt":  []byte("Quarterly report of the first quarter.\n"),
	}

	for filename, content := range uploads {
		t.Run(filename, func(t *testing.T) {
			engine, repository, queue, store := newUploadTestEngine(t)

			recorder := serveUpload(t, engine, uploadRequest(t, filename, content))
			if recorder.Code != http.StatusCreated {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
			}

			var created documentView
			decodeRegistrationResponse(t, recorder.Body, &created)
			documentID, err := uuid.Parse(created.ID)
			if err != nil {
				t.Fatalf("id = %q, want a server-generated uuid", created.ID)
			}

			row, ok := onlyRow(t, repository)
			if !ok {
				t.Fatal("the upload left no row behind")
			}
			if row.UploadStatus != "uploaded" || row.ProcessingStatus != "pending" {
				t.Errorf("lifecycles = (%q, %q), want (uploaded, pending)", row.UploadStatus, row.ProcessingStatus)
			}
			// Only the PDF has an extractor, so the other formats stay pending without ever becoming a processing failure.
			if wantQueued := row.FileExtension == validation.ExtensionPDF; wantQueued != (len(queue.enqueued) == 1) {
				t.Errorf("enqueued jobs = %v for a %q upload, want exactly one for a PDF only", queue.enqueued, row.FileExtension)
			}
			if len(queue.enqueued) == 1 && queue.enqueued[0] != documentID {
				t.Errorf("enqueued job names document %s, want %s", queue.enqueued[0], documentID)
			}
			if len(store.objects) != 1 {
				t.Errorf("stored objects = %d, want the one the upload wrote", len(store.objects))
			}
		})
	}
}

func TestCreateDocumentQueuesNoJobWhenTheUploadFails(t *testing.T) {
	engine, repository, queue, store := newUploadTestEngine(t)
	store.putError = errors.New("the object store is unavailable")

	recorder := serveUpload(t, engine, uploadRequest(t, "report.pdf", pdfUpload()))

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
	}
	if len(queue.enqueued) != 0 {
		t.Errorf("enqueued jobs = %v, want none for an upload that failed", queue.enqueued)
	}
	row, ok := onlyRow(t, repository)
	if !ok {
		t.Fatal("the failed upload left no row behind")
	}
	if row.UploadStatus != "failed" {
		t.Errorf("upload status = %q, want failed", row.UploadStatus)
	}
	if len(store.objects) != 0 {
		t.Errorf("objects = %d, want none after a failed write", len(store.objects))
	}
}

func TestCreateDocumentAbandonsTheUploadWhenTheEnqueueFails(t *testing.T) {
	engine, repository, queue, store := newUploadTestEngine(t)
	queue.enqueueError = errors.New("the job queue refused the insert")

	recorder := serveUpload(t, engine, uploadRequest(t, "report.pdf", pdfUpload()))

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"internal server error"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	if strings.Contains(recorder.Body.String(), "refused the insert") {
		t.Errorf("body = %s, must not carry the job queue failure", recorder.Body.String())
	}
	row, ok := onlyRow(t, repository)
	if !ok {
		t.Fatal("the upload left no row behind")
	}
	if row.UploadStatus != "failed" {
		t.Errorf("upload status = %q, want the upload abandoned", row.UploadStatus)
	}
	if len(store.objects) != 0 {
		t.Errorf("objects = %d, want the object of the abandoned upload deleted", len(store.objects))
	}
}

func TestCreateDocumentRejectsAnOversizedUpload(t *testing.T) {
	oversized := pdfUploadOfSize(t, int(unitMaxUploadBytes)+4096)

	tests := []struct {
		name          string
		contentLength bool
	}{
		{name: "with a declared length", contentLength: true},
		{name: "without a declared length", contentLength: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, repository, _, store := newUploadTestEngine(t)

			request := uploadRequest(t, "too-large.pdf", oversized)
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

			assertNoStoredObject(t, repository, store)
		})
	}
}

func TestCreateDocumentRejectsContentTheExtensionDoesNotPromise(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		content  []byte
		want     int
	}{
		{
			name:     "an image named as a document",
			filename: "screenshot.pdf",
			content:  append([]byte("\x89PNG\r\n\x1a\n"), []byte("\x00\x00\x00\rIHDR\x00\x00\x00\x01")...),
			want:     http.StatusUnprocessableEntity,
		},
		{
			name:     "an extension outside the allowlist",
			filename: "holiday.png",
			content:  []byte("\x89PNG\r\n\x1a\n"),
			want:     http.StatusUnsupportedMediaType,
		},
		{
			name:     "an empty upload",
			filename: "empty.txt",
			content:  nil,
			want:     http.StatusUnprocessableEntity,
		},
		{
			name:     "text with a NUL byte",
			filename: "binary.txt",
			content:  []byte("plain looking text\x00with a NUL byte"),
			want:     http.StatusUnprocessableEntity,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, repository, _, store := newUploadTestEngine(t)

			recorder := serveUpload(t, engine, uploadRequest(t, test.filename, test.content))
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}
			if body := recorder.Body.String(); strings.Contains(body, test.filename) {
				t.Errorf("body = %s, must not carry the filename", body)
			}

			// The content never became a document, so no row was reserved for it.
			if len(repository.documents) != 0 {
				t.Errorf("rows = %d, want none for an upload rejected before the reservation", len(repository.documents))
			}
			if len(store.objects) != 0 {
				t.Errorf("objects = %d, want none", len(store.objects))
			}
		})
	}
}

func TestCreateDocumentRejectsAnArchiveThatIsNoPackage(t *testing.T) {
	engine, repository, _, store := newUploadTestEngine(t)

	// The ZIP signature and the archive type pass the pre-upload check, so the stored check decides the package is no OOXML document.
	brokenPackage := zipUpload(t, zipEntry{name: "notes.txt", body: []byte("an archive without the package part")})
	recorder := serveUpload(t, engine, uploadRequest(t, "broken.docx", brokenPackage))

	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnprocessableEntity, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"invalid upload content"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}

	row, ok := onlyRow(t, repository)
	if !ok {
		t.Fatal("the rejected upload left no row behind")
	}
	if row.UploadStatus != "failed" {
		t.Errorf("upload status = %q, want failed", row.UploadStatus)
	}
	if len(store.objects) != 0 {
		t.Errorf("objects = %d, want the written object deleted", len(store.objects))
	}
	if len(store.deleteCalls) != 1 || store.deleteCalls[0] != row.StorageKey {
		t.Errorf("Delete() calls = %v, want one call for %q", store.deleteCalls, row.StorageKey)
	}
}

func TestLoggableErrorDropsUntrustedSQLState(t *testing.T) {
	err := loggableError(fmt.Errorf("reserve document: %w", &pgconn.PgError{Code: "X\nY"}))

	if strings.Contains(err.Error(), "\n") {
		t.Errorf("error = %q, must not carry untrusted SQLSTATE text", err)
	}
	if err.Error() != "database error" {
		t.Errorf("error = %q, want the keyless message", err)
	}
}

func TestLoggableErrorLeavesAnErrorWithoutDatabaseDetailAlone(t *testing.T) {
	err := errors.New("the object store refused the write")

	if logged := loggableError(err); logged != err {
		t.Errorf("loggableError() = %v, want the error unchanged", logged)
	}
}

// TestWriteDocumentFailureMapsAConstraintWithoutItsStorageKey covers the unique-constraint answer a duplicate reserve draws: the response stays generic and the mapped error an operator sees carries the SQLSTATE only.
func TestWriteDocumentFailureMapsAConstraintWithoutItsStorageKey(t *testing.T) {
	key := "users/" + uploadTestUser.String() + "/" + uuid.NewString()
	constraint := fmt.Sprintf(`duplicate key value violates unique constraint "documents_storage_key_key"`+
		` (SQLSTATE 23505) Key (storage_key)=(%s) already exists.`, key)

	recorder := httptest.NewRecorder()
	ginContext, _ := gin.CreateTestContext(recorder)

	err := fmt.Errorf("reserve document: %w", &pgconn.PgError{Code: "23505", Message: constraint})
	writeDocumentFailure(ginContext, testLogger(t), err)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
	if got, want := recorder.Body.String(), `{"error":"internal server error"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}

	mapped := loggableError(err)
	if got, want := mapped.Error(), "database error (SQLSTATE 23505)"; got != want {
		t.Errorf("loggableError() = %q, want %q", got, want)
	}
	for _, secret := range []string{key, "documents_storage_key_key", "duplicate key value"} {
		if strings.Contains(mapped.Error(), secret) {
			t.Errorf("loggableError() = %q, must not carry %q", mapped.Error(), secret)
		}
	}
}

// notAPackage is an archive that passes the pre-upload checks but is no OOXML package, so the stored check fails it after the object is written.
func notAPackage(t *testing.T) []byte {
	t.Helper()

	return zipUpload(t, zipEntry{name: "notes.txt", body: []byte("an archive without the package part")})
}

func TestDiscardObjectRetriesWithinTheBound(t *testing.T) {
	tests := []struct {
		name           string
		deleteFailures int
		wantError      bool
		wantObject     bool
	}{
		{name: "a delete that recovers", deleteFailures: discardAttempts - 1, wantObject: false},
		{name: "a delete that keeps failing", deleteFailures: discardAttempts, wantError: true, wantObject: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := newFakeStore(unitMaxUploadBytes)
			store.objects[documentRowKey] = []byte("the object a failed upload left behind")
			store.deleteError = errors.New("the object store refuses the delete")
			store.deleteFailures = test.deleteFailures

			err := discardObject(context.Background(), store, documentRowKey)

			switch {
			case test.wantError && !errors.Is(err, store.deleteError):
				t.Fatalf("discardObject() error = %v, want the delete error", err)
			case !test.wantError && err != nil:
				t.Fatalf("discardObject() error = %v, want nil", err)
			}
			if len(store.deleteCalls) != discardAttempts {
				t.Errorf("Delete() calls = %d, want the bounded %d", len(store.deleteCalls), discardAttempts)
			}
			for _, key := range store.deleteCalls {
				if key != documentRowKey {
					t.Errorf("Delete() key = %q, want %q", key, documentRowKey)
				}
			}
			if _, stored := store.objects[documentRowKey]; stored != test.wantObject {
				t.Errorf("object still stored = %t, want %t", stored, test.wantObject)
			}
		})
	}
}

func TestDiscardObjectStopsWhenTheRequestAlreadyEnded(t *testing.T) {
	store := newFakeStore(unitMaxUploadBytes)
	store.objects[documentRowKey] = []byte("the object a failed upload left behind")
	store.failEveryDelete(errors.New("the object store refuses the delete"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := discardObject(ctx, store, documentRowKey)

	if !errors.Is(err, store.deleteError) {
		t.Fatalf("discardObject() error = %v, want the delete error", err)
	}
	if len(store.deleteCalls) != 1 {
		t.Errorf("Delete() calls = %d, want one before the request ended", len(store.deleteCalls))
	}
}

func TestCreateDocumentStopsRetryingTheDeleteWhenTheRequestEnds(t *testing.T) {
	store := newFakeStore(unitMaxUploadBytes)
	store.failEveryDelete(errors.New("the object store refuses the delete"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	engine, repository, _, _ := newUploadTestEngineOver(t, disconnectingStore{fakeStore: store, disconnect: cancel})
	request := uploadRequest(t, "broken.docx", notAPackage(t)).WithContext(ctx)

	recorder := serveRequest(engine, request)

	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnprocessableEntity, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"invalid upload content"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	if len(store.deleteCalls) != 1 {
		t.Errorf("Delete() calls = %d, want one before the request ended", len(store.deleteCalls))
	}

	row, ok := onlyRow(t, repository)
	if !ok {
		t.Fatal("the failed upload left no row behind")
	}
	if row.UploadStatus != "uploading" {
		t.Errorf("upload status = %q, want uploading, because MarkFailed never ran", row.UploadStatus)
	}
	if len(store.objects[row.StorageKey]) == 0 {
		t.Error("the object is gone, want the failed delete to leave it behind")
	}
}

func TestCreateDocumentLeavesTheRowRecoverableWhenTheDeleteKeepsFailing(t *testing.T) {
	engine, repository, _, store := newUploadTestEngine(t)
	store.failEveryDelete(errors.New("the object store refuses the delete"))

	recorder := serveUpload(t, engine, uploadRequest(t, "broken.docx", notAPackage(t)))

	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnprocessableEntity, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"invalid upload content"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	for _, secret := range []string{"refuses the delete", "users/"} {
		if strings.Contains(recorder.Body.String(), secret) {
			t.Errorf("body = %s, must not carry %q", recorder.Body.String(), secret)
		}
	}
	if len(store.deleteCalls) != discardAttempts {
		t.Errorf("Delete() calls = %d, want the bounded %d", len(store.deleteCalls), discardAttempts)
	}

	row, ok := onlyRow(t, repository)
	if !ok {
		t.Fatal("the failed upload left no row behind")
	}
	if row.UploadStatus != "uploading" {
		t.Errorf("upload status = %q, want uploading, so the recovery pass still reconciles the row", row.UploadStatus)
	}
	if len(store.objects[row.StorageKey]) == 0 {
		t.Error("the object is gone, want the failed delete to leave it behind")
	}

	// The row never left uploading, so the guarded transition a recovery pass runs still applies to it.
	applied, err := repository.MarkFailed(context.Background(), row.UserID, row.ID)
	if err != nil || !applied {
		t.Errorf("MarkFailed() = (%t, %v), want the row recoverable", applied, err)
	}
}

func TestCreateDocumentRejectsAMalformedRequest(t *testing.T) {
	tests := []struct {
		name    string
		request func(*testing.T) *http.Request
	}{
		{
			name: "a body that is not multipart",
			request: func(*testing.T) *http.Request {
				request := httptest.NewRequest(http.MethodPost, "/documents", strings.NewReader("not multipart"))
				request.Header.Set("Content-Type", "text/plain")
				return request
			},
		},
		{
			name: "a request without any part",
			request: func(t *testing.T) *http.Request {
				return uploadRequestWithParts(t, nil)
			},
		},
		{
			name: "a part that is not named file",
			request: func(t *testing.T) *http.Request {
				return uploadRequestWithParts(t, []uploadPart{{name: "document", filename: "report.pdf", content: pdfUpload()}})
			},
		},
		{
			name: "a file part without a filename",
			request: func(t *testing.T) *http.Request {
				return uploadRequestWithParts(t, []uploadPart{{name: fileField, content: pdfUpload()}})
			},
		},
		{
			name: "a request with a second part",
			request: func(t *testing.T) *http.Request {
				return uploadRequestWithParts(t, []uploadPart{
					{name: fileField, filename: "report.pdf", content: pdfUpload()},
					{name: fileField, filename: "second.pdf", content: pdfUpload()},
				})
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, repository, _, store := newUploadTestEngine(t)

			recorder := serveRequest(engine, test.request(t))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"invalid upload request"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}

			assertNoStoredObject(t, repository, store)
		})
	}
}

func TestCreateDocumentSanitizesTheFilenameItStores(t *testing.T) {
	engine, _, _, _ := newUploadTestEngine(t)

	recorder := serveUpload(t, engine, uploadRequest(t, "../../etc/report.pdf", pdfUpload()))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	var created documentView
	decodeRegistrationResponse(t, recorder.Body, &created)
	if created.OriginalFilename != "report.pdf" {
		t.Errorf("original filename = %q, want %q", created.OriginalFilename, "report.pdf")
	}
	if strings.Contains(recorder.Body.String(), "../") {
		t.Error("the body carries the path the client sent, want the sanitized name")
	}
}

func TestCreateDocumentMarksTheDocumentFailedWhenStorageFails(t *testing.T) {
	engine, repository, _, store := newUploadTestEngine(t)
	store.putError = errors.New("the object store is unavailable")

	recorder := serveUpload(t, engine, uploadRequest(t, "report.pdf", pdfUpload()))

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"internal server error"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	for _, internal := range []string{"unavailable", "goroutine", "SELECT", "stack"} {
		if strings.Contains(recorder.Body.String(), internal) {
			t.Errorf("body = %s, must not carry %q", recorder.Body.String(), internal)
		}
	}

	row, ok := onlyRow(t, repository)
	if !ok {
		t.Fatal("the failed upload left no row behind")
	}
	if row.UploadStatus != "failed" {
		t.Errorf("upload status = %q, want failed", row.UploadStatus)
	}
	if len(store.objects) != 0 {
		t.Errorf("objects = %d, want none after a failed write", len(store.objects))
	}
}

func TestCreateDocumentGivesEveryUploadItsOwnIdentity(t *testing.T) {
	engine, repository, _, store := newUploadTestEngine(t)

	first := serveUpload(t, engine, uploadRequest(t, "duplicate.pdf", pdfUpload()))
	second := serveUpload(t, engine, uploadRequest(t, "duplicate.pdf", pdfUpload()))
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
	if len(store.objects) != len(repository.documents) || len(store.objects) != 2 {
		t.Errorf("objects = %d over %d rows, want one private object per upload",
			len(store.objects), len(repository.documents))
	}
	for key := range store.objects {
		if !strings.HasPrefix(key, "users/"+uploadTestUser.String()+"/") {
			t.Errorf("object key = %q, want the owner's key prefix", key)
		}
	}
}

func TestReadDocumentAnswersTheOwnerOnly(t *testing.T) {
	engine, _, _, _ := newUploadTestEngine(t)

	recorder := serveUpload(t, engine, uploadRequest(t, "report.pdf", pdfUpload()))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("upload status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	var created documentView
	decodeRegistrationResponse(t, recorder.Body, &created)

	read := serveSeedDocumentRead(t, engine, created.ID)
	if read.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", read.Code, http.StatusOK, read.Body.String())
	}
	var readBack documentView
	decodeRegistrationResponse(t, read.Body, &readBack)
	if readBack.ID != created.ID || readBack.UploadStatus != "uploaded" {
		t.Errorf("document = %+v, want the stored one", readBack)
	}
	if strings.Contains(read.Body.String(), "users/") {
		t.Errorf("body = %s, must not carry the storage key", read.Body.String())
	}

	// Another user's document and a document that does not exist are answered the same way.
	if otherUser := serveDocumentReadAs(t, engine, uuid.NewString(), created.ID); otherUser.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d for another user's document, body = %s",
			otherUser.Code, http.StatusNotFound, otherUser.Body.String())
	}
	unknown := serveSeedDocumentRead(t, engine, uuid.NewString())
	if unknown.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d for an unknown document, body = %s",
			unknown.Code, http.StatusNotFound, unknown.Body.String())
	}
	if got, want := unknown.Body.String(), `{"error":"document not found"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestListDocumentsReturnsOnlyActiveDocumentsOrderedNewestFirst(t *testing.T) {
	engine, repository, _, _ := newUploadTestEngine(t)

	first := serveUpload(t, engine, uploadRequest(t, "first.pdf", pdfUpload()))
	var firstDocument documentView
	decodeRegistrationResponse(t, first.Body, &firstDocument)

	second := serveUpload(t, engine, uploadRequest(t, "second.pdf", pdfUpload()))
	var secondDocument documentView
	decodeRegistrationResponse(t, second.Body, &secondDocument)

	third := serveUpload(t, engine, uploadRequest(t, "third.pdf", pdfUpload()))
	var thirdDocument documentView
	decodeRegistrationResponse(t, third.Body, &thirdDocument)

	thirdID, err := uuid.Parse(thirdDocument.ID)
	if err != nil {
		t.Fatalf("id = %q, want a server-generated uuid", thirdDocument.ID)
	}
	repository.documents[thirdID].DeletionStatus = "deleting"

	otherUser := uuid.New()
	repository.documents[uuid.New()] = &documents.Document{
		ID:               uuid.New(),
		UserID:           otherUser,
		OriginalFilename: "other.pdf",
		StorageKey:       "users/" + otherUser.String() + "/other",
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    1024,
		UploadStatus:     "uploaded",
		ProcessingStatus: "pending",
		DeletionStatus:   "active",
		CreatedAt:        time.Now().UTC(),
		UpdatedAt:        time.Now().UTC(),
	}

	recorder := serveDocumentListAs(t, engine, uploadTestUser.String())
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	body := recorder.Body.String()
	var response struct {
		Documents []documentView `json:"documents"`
	}
	decodeRegistrationResponse(t, strings.NewReader(body), &response)

	if len(response.Documents) != 2 {
		t.Fatalf("documents = %d, want 2", len(response.Documents))
	}
	if response.Documents[0].ID != secondDocument.ID || response.Documents[1].ID != firstDocument.ID {
		t.Errorf("order = [%s, %s], want [%s, %s] (newest first)",
			response.Documents[0].ID, response.Documents[1].ID, secondDocument.ID, firstDocument.ID)
	}
	for _, document := range response.Documents {
		if document.DeletionStatus != "active" {
			t.Errorf("deletion status = %q, want active", document.DeletionStatus)
		}
		if strings.Contains(body, "users/") {
			t.Errorf("body = %s, must not carry the storage key", body)
		}
	}
}

func TestListDocumentsCarriesTheCompletionTime(t *testing.T) {
	engine, repository, _, _ := newUploadTestEngine(t)

	uploaded := serveUpload(t, engine, uploadRequest(t, "report.pdf", pdfUpload()))
	var created documentView
	decodeRegistrationResponse(t, uploaded.Body, &created)

	documentID, err := uuid.Parse(created.ID)
	if err != nil {
		t.Fatalf("id = %q, want a server-generated uuid", created.ID)
	}
	completedAt := repository.documents[documentID].CreatedAt.Add(time.Minute)
	repository.documents[documentID].ProcessingStatus = "completed"
	repository.documents[documentID].CompletedAt = &completedAt

	recorder := serveDocumentListAs(t, engine, uploadTestUser.String())
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	var response struct {
		Documents []documentView `json:"documents"`
	}
	decodeRegistrationResponse(t, recorder.Body, &response)

	if len(response.Documents) != 1 {
		t.Fatalf("documents = %d, want 1", len(response.Documents))
	}
	if response.Documents[0].CompletedAt == nil || !response.Documents[0].CompletedAt.Equal(completedAt) {
		t.Errorf("completed_at = %v, want %v", response.Documents[0].CompletedAt, completedAt)
	}
}

func TestListDocumentsReturnsEmptyForNoDocuments(t *testing.T) {
	engine, _, _, _ := newUploadTestEngine(t)

	recorder := serveDocumentListAs(t, engine, uploadTestUser.String())
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	body := recorder.Body.String()
	var response struct {
		Documents []documentView `json:"documents"`
	}
	decodeRegistrationResponse(t, strings.NewReader(body), &response)

	if len(response.Documents) != 0 {
		t.Errorf("documents = %d, want 0", len(response.Documents))
	}
	if got, want := body, `{"documents":[]}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestListDocumentsExcludesDeletingDocuments(t *testing.T) {
	engine, repository, _, _ := newUploadTestEngine(t)

	uploaded := serveUpload(t, engine, uploadRequest(t, "report.pdf", pdfUpload()))
	var created documentView
	decodeRegistrationResponse(t, uploaded.Body, &created)

	documentID, err := uuid.Parse(created.ID)
	if err != nil {
		t.Fatalf("id = %q, want a server-generated uuid", created.ID)
	}
	repository.documents[documentID].DeletionStatus = "deleting"

	recorder := serveDocumentListAs(t, engine, uploadTestUser.String())
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	var response struct {
		Documents []documentView `json:"documents"`
	}
	decodeRegistrationResponse(t, recorder.Body, &response)

	if len(response.Documents) != 0 {
		t.Errorf("documents = %d, want 0 for a document under deletion", len(response.Documents))
	}
}

func TestListDocumentsScopesToOwner(t *testing.T) {
	engine, repository, _, _ := newUploadTestEngine(t)

	uploaded := serveUpload(t, engine, uploadRequest(t, "owner.pdf", pdfUpload()))
	var created documentView
	decodeRegistrationResponse(t, uploaded.Body, &created)

	otherUser := uuid.New()
	repository.documents[uuid.New()] = &documents.Document{
		ID:               uuid.New(),
		UserID:           otherUser,
		OriginalFilename: "other.pdf",
		StorageKey:       "users/" + otherUser.String() + "/other",
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    1024,
		UploadStatus:     "uploaded",
		ProcessingStatus: "pending",
		DeletionStatus:   "active",
		CreatedAt:        time.Now().UTC(),
		UpdatedAt:        time.Now().UTC(),
	}

	ownerRecorder := serveDocumentListAs(t, engine, uploadTestUser.String())
	if ownerRecorder.Code != http.StatusOK {
		t.Fatalf("owner status = %d, want %d, body = %s", ownerRecorder.Code, http.StatusOK, ownerRecorder.Body.String())
	}

	var ownerResponse struct {
		Documents []documentView `json:"documents"`
	}
	decodeRegistrationResponse(t, ownerRecorder.Body, &ownerResponse)

	if len(ownerResponse.Documents) != 1 || ownerResponse.Documents[0].ID != created.ID {
		t.Errorf("owner list = %+v, want only the owner's document", ownerResponse.Documents)
	}

	otherRecorder := serveDocumentListAs(t, engine, otherUser.String())
	if otherRecorder.Code != http.StatusOK {
		t.Fatalf("other user status = %d, want %d, body = %s", otherRecorder.Code, http.StatusOK, otherRecorder.Body.String())
	}

	var otherResponse struct {
		Documents []documentView `json:"documents"`
	}
	decodeRegistrationResponse(t, otherRecorder.Body, &otherResponse)

	if len(otherResponse.Documents) != 1 {
		t.Fatalf("other user documents = %d, want 1", len(otherResponse.Documents))
	}
	if otherResponse.Documents[0].ID == created.ID {
		t.Error("the other user's list carries the owner's document")
	}
}

// TestNewProcessingErrorMapsTheTerminalFailureStateOntoSafeExplanations checks that every persisted state maps onto the bounded explanations, and only the terminal failure states onto one at all.
func TestNewProcessingErrorMapsTheTerminalFailureStateOntoSafeExplanations(t *testing.T) {
	tests := []struct {
		name             string
		uploadStatus     string
		processingStatus string
		wantCategory     string
	}{
		{name: "a failed upload", uploadStatus: "failed", processingStatus: "pending", wantCategory: uploadFailureCategory},
		{name: "a failed upload whose processing never settled", uploadStatus: "failed", processingStatus: "failed", wantCategory: uploadFailureCategory},
		{name: "a failed processing attempt", uploadStatus: "uploaded", processingStatus: "failed", wantCategory: processingFailureCategory},
		{name: "a reserved upload", uploadStatus: "uploading", processingStatus: "pending"},
		{name: "a stored upload awaiting the worker", uploadStatus: "uploaded", processingStatus: "pending"},
		{name: "a document being extracted", uploadStatus: "uploaded", processingStatus: "extracting"},
		{name: "a document being summarized", uploadStatus: "uploaded", processingStatus: "summarizing"},
		{name: "a completed document", uploadStatus: "uploaded", processingStatus: "completed"},
	}

	wantMessages := map[string]string{
		uploadFailureCategory:     uploadFailureMessage,
		processingFailureCategory: processingFailureMessage,
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			document := &documents.Document{UploadStatus: test.uploadStatus, ProcessingStatus: test.processingStatus}

			failure := newProcessingError(document)
			if again := newProcessingError(document); fmt.Sprintf("%+v", failure) != fmt.Sprintf("%+v", again) {
				t.Errorf("the mapping is not deterministic: %+v then %+v", failure, again)
			}
			if test.wantCategory == "" {
				if failure != nil {
					t.Fatalf("processing error = %+v, want none for a document that reached no terminal failure state", failure)
				}

				return
			}
			if failure == nil {
				t.Fatalf("processing error = nil, want the %q category", test.wantCategory)
			}
			if failure.Category != test.wantCategory {
				t.Errorf("category = %q, want %q", failure.Category, test.wantCategory)
			}
			if want := wantMessages[failure.Category]; failure.Message != want {
				t.Errorf("message = %q, want the stable %q", failure.Message, want)
			}
		})
	}
}

// TestReadDocumentReportsTheSafeProcessingFailure answers a failed document with the bounded explanation of its terminal state, and answers another user's failed document the way a missing one is answered.
func TestReadDocumentReportsTheSafeProcessingFailure(t *testing.T) {
	tests := []struct {
		name         string
		document     documents.Document
		wantCategory string
		wantMessage  string
	}{
		{
			name:         "a failed upload",
			document:     documents.Document{OriginalFilename: "report.pdf", FileExtension: "pdf", UploadStatus: "failed", ProcessingStatus: "pending"},
			wantCategory: uploadFailureCategory,
			wantMessage:  uploadFailureMessage,
		},
		{
			name:         "a failed processing attempt",
			document:     documents.Document{OriginalFilename: "report.pdf", FileExtension: "pdf", UploadStatus: "uploaded", ProcessingStatus: "failed"},
			wantCategory: processingFailureCategory,
			wantMessage:  processingFailureMessage,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, repository, _, _ := newUploadTestEngine(t)
			seeded := seedDocument(t, repository, test.document)

			recorder := serveSeedDocumentRead(t, engine, seeded.ID.String())
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
			}

			body := recorder.Body.String()
			var read documentView
			decodeRegistrationResponse(t, strings.NewReader(body), &read)
			if read.ProcessingError == nil {
				t.Fatalf("processing error = nil, want the %q category", test.wantCategory)
			}
			if read.ProcessingError.Category != test.wantCategory {
				t.Errorf("category = %q, want %q", read.ProcessingError.Category, test.wantCategory)
			}
			if read.ProcessingError.Message != test.wantMessage {
				t.Errorf("message = %q, want %q", read.ProcessingError.Message, test.wantMessage)
			}
			assertNoInternalDetail(t, body)

			otherUser := serveDocumentReadAs(t, engine, uuid.NewString(), seeded.ID.String())
			if otherUser.Code != http.StatusNotFound {
				t.Errorf("status = %d, want %d for another user's failed document, body = %s",
					otherUser.Code, http.StatusNotFound, otherUser.Body.String())
			}
			assertNoInternalDetail(t, otherUser.Body.String())
		})
	}
}

// TestReadDocumentCarriesNoProcessingErrorForNonFailedStates keeps the field null for every document that reached no terminal failure state.
func TestReadDocumentCarriesNoProcessingErrorForNonFailedStates(t *testing.T) {
	states := []struct {
		name             string
		uploadStatus     string
		processingStatus string
	}{
		{name: "a reserved upload", uploadStatus: "uploading", processingStatus: "pending"},
		{name: "a stored upload awaiting the worker", uploadStatus: "uploaded", processingStatus: "pending"},
		{name: "a document being extracted", uploadStatus: "uploaded", processingStatus: "extracting"},
		{name: "a document being summarized", uploadStatus: "uploaded", processingStatus: "summarizing"},
		{name: "a completed document", uploadStatus: "uploaded", processingStatus: "completed"},
	}

	for _, state := range states {
		t.Run(state.name, func(t *testing.T) {
			engine, repository, _, _ := newUploadTestEngine(t)
			seeded := seedDocument(t, repository, documents.Document{
				OriginalFilename: "report.pdf",
				FileExtension:    "pdf",
				UploadStatus:     state.uploadStatus,
				ProcessingStatus: state.processingStatus,
			})

			recorder := serveSeedDocumentRead(t, engine, seeded.ID.String())
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
			}

			body := recorder.Body.String()
			var read documentView
			decodeRegistrationResponse(t, strings.NewReader(body), &read)
			if read.ProcessingError != nil {
				t.Errorf("processing error = %+v, want none", read.ProcessingError)
			}
			if !strings.Contains(body, `"processing_error":null`) {
				t.Errorf("body = %s, want the field answered as null", body)
			}
		})
	}
}

// TestListDocumentsCarriesTheSafeProcessingFailure answers the failed documents of the owner's library with the same bounded explanation the read answers.
func TestListDocumentsCarriesTheSafeProcessingFailure(t *testing.T) {
	engine, repository, _, _ := newUploadTestEngine(t)

	failedUpload := seedDocument(t, repository, documents.Document{
		OriginalFilename: "broken.pdf",
		FileExtension:    "pdf",
		UploadStatus:     "failed",
		ProcessingStatus: "pending",
	})
	failedProcessing := seedDocument(t, repository, documents.Document{
		OriginalFilename: "unreadable.pdf",
		FileExtension:    "pdf",
		UploadStatus:     "uploaded",
		ProcessingStatus: "failed",
	})
	completed := seedDocument(t, repository, documents.Document{
		OriginalFilename: "report.pdf",
		FileExtension:    "pdf",
		UploadStatus:     "uploaded",
		ProcessingStatus: "completed",
	})

	recorder := serveDocumentListAs(t, engine, uploadTestUser.String())
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	var response struct {
		Documents []documentView `json:"documents"`
	}
	body := recorder.Body.String()
	decodeRegistrationResponse(t, strings.NewReader(body), &response)
	if len(response.Documents) != 3 {
		t.Fatalf("documents = %d, want 3", len(response.Documents))
	}

	reported := make(map[string]*processingErrorView, len(response.Documents))
	for _, document := range response.Documents {
		reported[document.ID] = document.ProcessingError
	}
	for _, want := range []struct {
		id       uuid.UUID
		category string
	}{
		{id: failedUpload.ID, category: uploadFailureCategory},
		{id: failedProcessing.ID, category: processingFailureCategory},
	} {
		failure, ok := reported[want.id.String()]
		if !ok || failure == nil {
			t.Fatalf("document %s carries no processing error, want the %q category", want.id, want.category)
		}
		if failure.Category != want.category {
			t.Errorf("document %s category = %q, want %q", want.id, failure.Category, want.category)
		}
	}
	if failure := reported[completed.ID.String()]; failure != nil {
		t.Errorf("completed document carries %+v, want none", failure)
	}
	assertNoInternalDetail(t, body)
}

// assertNoInternalDetail reports a response body that repeats any failure detail the server keeps to itself.
func assertNoInternalDetail(t *testing.T, body string) {
	t.Helper()

	for _, forbidden := range []string{"users/", "last_error", "error_message", "openrouter", "provider", "goroutine", "stack"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("body = %s, must not carry %q", body, forbidden)
		}
	}
}

// seedDocument stores one document row for the seeded identity, so a read or list case can put a document into a lifecycle state.
func seedDocument(t *testing.T, repository *fakeRepository, document documents.Document) documents.Document {
	t.Helper()

	seeded := document
	if seeded.ID == uuid.Nil {
		seeded.ID = uuid.New()
	}
	if seeded.UserID == uuid.Nil {
		seeded.UserID = uploadTestUser
	}
	now := time.Now().UTC()
	if seeded.CreatedAt.IsZero() {
		seeded.CreatedAt = now
	}
	seeded.UpdatedAt = now
	if seeded.MIMEType == "" {
		seeded.MIMEType = "application/pdf"
	}
	if seeded.FileSizeBytes == 0 {
		seeded.FileSizeBytes = 2048
	}
	if seeded.DeletionStatus == "" {
		seeded.DeletionStatus = "active"
	}
	repository.documents[seeded.ID] = &seeded

	return seeded
}

// newUploadTestEngine serves the document routes with the collaborators a case supplies, so the failure mapping can be exercised without a database.
func newUploadTestEngine(t *testing.T) (*gin.Engine, *fakeRepository, *fakeJobQueue, *fakeStore) {
	t.Helper()

	store := newFakeStore(unitMaxUploadBytes)
	engine, repository, queue, _ := newUploadTestEngineOver(t, store)

	return engine, repository, queue, store
}

// newUploadTestEngineOver serves the document routes over the store the case supplies, which a case can wrap in one that fails its deletes.
func newUploadTestEngineOver(t *testing.T, store storage.ObjectStorage) (*gin.Engine, *fakeRepository, *fakeJobQueue, *fakeSummaryRepository) {
	t.Helper()

	// Production mode keeps Gin quiet so the tests do not depend on global debug output.
	previous := gin.Mode()
	t.Cleanup(func() { gin.SetMode(previous) })
	gin.SetMode(gin.ReleaseMode)

	repository := newFakeRepository()
	queue := newFakeJobQueue()
	summaries := newFakeSummaryRepository()
	service := newDocumentService(repository, store, queue, unitMaxUploadBytes)
	handlers := documentHandlers{
		service:   service,
		summaries: newSummaryService(service, summaries),
		logger:    testLogger(t),
	}

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		// requireAuth establishes the identity in production; the unit test seeds the one it would store, or the one a header names.
		userID := uploadTestUser.String()
		if other := c.GetHeader("X-Test-User"); other != "" {
			userID = other
		}
		c.Set(sessionKey{}, requestSession{User: identity{ID: userID}})
		c.Next()
	})
	engine.POST("/documents", handlers.create)
	engine.GET("/documents", handlers.list)
	engine.GET("/documents/:id", handlers.read)
	engine.GET("/documents/:id/summary", handlers.readSummary)
	engine.GET("/documents/:id/summary/download", handlers.downloadSummary)

	return engine, repository, queue, summaries
}

// assertNoStoredObject reports a run that left neither a row implying a stored file nor an object behind.
func assertNoStoredObject(t *testing.T, repository *fakeRepository, store *fakeStore) {
	t.Helper()

	for _, document := range repository.documents {
		if document.UploadStatus != "failed" {
			t.Errorf("upload status = %q, want failed for document %s", document.UploadStatus, document.ID)
		}
	}
	if len(store.objects) != 0 {
		t.Errorf("objects = %d, want none", len(store.objects))
	}
}

// onlyRow returns the one row of a repository, so a test can inspect what the handler settled.
func onlyRow(t *testing.T, repository *fakeRepository) (*documents.Document, bool) {
	t.Helper()

	if len(repository.documents) != 1 {
		return nil, false
	}
	for _, document := range repository.documents {
		return document, true
	}

	return nil, false
}

// uploadPart is one part of a hand-built multipart request; a part without a filename is a plain form field.
type uploadPart struct {
	name     string
	filename string
	content  []byte
}

// uploadRequest builds a multipart request that carries one file part.
func uploadRequest(t *testing.T, filename string, content []byte) *http.Request {
	t.Helper()

	return uploadRequestWithParts(t, []uploadPart{{name: fileField, filename: filename, content: content}})
}

// uploadRequestWithParts builds a multipart request from the parts, leaving the request builder in control of the boundary.
func uploadRequestWithParts(t *testing.T, parts []uploadPart) *http.Request {
	t.Helper()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, part := range parts {
		var field io.Writer
		var err error
		if part.filename == "" {
			field, err = writer.CreateFormField(part.name)
		} else {
			field, err = writer.CreateFormFile(part.name, part.filename)
		}
		if err != nil {
			t.Fatalf("create part %q error = %v", part.name, err)
		}
		if _, err := field.Write(part.content); err != nil {
			t.Fatalf("write part %q error = %v", part.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer error = %v", err)
	}

	request := httptest.NewRequest(http.MethodPost, "/documents", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())

	return request
}

// hiddenLengthBody hides the length of the request body, so a handler cannot lean on the size metadata a client sent.
type hiddenLengthBody struct {
	reader io.Reader
}

func (h hiddenLengthBody) Read(p []byte) (int, error) {
	return h.reader.Read(p)
}

// withoutContentLength serves a request whose body length is unknown, the way a client that streams its request does.
func withoutContentLength(request *http.Request) *http.Request {
	request.Body = io.NopCloser(hiddenLengthBody{reader: request.Body})
	request.ContentLength = -1

	return request
}

// serveUpload serves a prepared multipart request for the seeded identity.
func serveUpload(t *testing.T, engine *gin.Engine, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()

	return serveRequest(engine, request)
}

func serveRequest(engine *gin.Engine, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

// serveSeedDocumentRead reads a document for the seeded identity.
func serveSeedDocumentRead(t *testing.T, engine *gin.Engine, documentID string) *httptest.ResponseRecorder {
	t.Helper()

	return serveDocumentReadAs(t, engine, uploadTestUser.String(), documentID)
}

// serveDocumentReadAs reads a document as another user, which is how a cross-user read is served.
func serveDocumentReadAs(t *testing.T, engine *gin.Engine, userID, documentID string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/documents/"+documentID, nil)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set("X-Test-User", userID)
	engine.ServeHTTP(recorder, request)

	return recorder
}

// serveDocumentListAs lists the documents of one user, which is how a cross-user list is served.
func serveDocumentListAs(t *testing.T, engine *gin.Engine, userID string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/documents", nil)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set("X-Test-User", userID)
	engine.ServeHTTP(recorder, request)

	return recorder
}

// pdfUpload builds a minimal PDF: the ISO 32000 header, the trailer keyword, and the EOF marker at the end.
func pdfUpload() []byte {
	return []byte("%PDF-1.7\n" +
		"1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"xref\n0 2\ntrailer<</Size 2/Root 1 0 R>>\n" +
		"startxref\n123\n%%EOF\n")
}

// pdfUploadOfSize pads a valid PDF with comment lines so it holds exactly total bytes.
func pdfUploadOfSize(t *testing.T, total int) []byte {
	t.Helper()

	const (
		header  = "%PDF-1.7\n"
		trailer = "startxref\n0\n%%EOF\n"
	)
	padding := total - len(header) - len(trailer)
	if padding < 0 {
		t.Fatalf("a PDF cannot be shorter than %d bytes, got %d", len(header)+len(trailer), total)
	}

	return []byte(header + strings.Repeat("%", padding-1) + "\n" + trailer)
}

// ooxmlPackageParts are the package parts a minimal archive of each OOXML type carries.
var ooxmlPackageParts = map[string]string{
	validation.ExtensionDOCX: "word/document.xml",
	validation.ExtensionXLSX: "xl/workbook.xml",
	validation.ExtensionPPTX: "ppt/presentation.xml",
}

// contentTypesPart is the package part every OOXML format must carry.
const contentTypesPart = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/></Types>`

// ooxmlUpload builds a minimal but structurally valid OOXML package for the extension.
func ooxmlUpload(t *testing.T, extension string) []byte {
	t.Helper()

	part, ok := ooxmlPackageParts[extension]
	if !ok {
		t.Fatalf("extension %q has no OOXML package part", extension)
	}

	return zipUpload(t,
		zipEntry{name: "[Content_Types].xml", body: []byte(contentTypesPart)},
		zipEntry{name: part, body: []byte(`<?xml version="1.0"?><part/>`)},
	)
}

// zipEntry is one entry of a test archive.
type zipEntry struct {
	name string
	body []byte
}

// zipUpload builds a ZIP archive from the entries.
func zipUpload(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()

	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		part, err := writer.Create(entry.name)
		if err != nil {
			t.Fatalf("create entry %q error = %v", entry.name, err)
		}
		if _, err := part.Write(entry.body); err != nil {
			t.Fatalf("write entry %q error = %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip writer error = %v", err)
	}

	return buffer.Bytes()
}

// extensionOf returns the extension of a filename with the leading dot.
func extensionOf(filename string) string {
	if index := strings.LastIndex(filename, "."); index >= 0 {
		return filename[index:]
	}

	return ""
}

// fakeRepository is an in-memory documentRepository that keeps the states of the guarded transitions.
type fakeRepository struct {
	documents    map[uuid.UUID]*documents.Document
	reserveError error
}

func newFakeRepository() *fakeRepository {
	return &fakeRepository{documents: make(map[uuid.UUID]*documents.Document)}
}

func (f *fakeRepository) Reserve(_ context.Context, params documents.ReserveParams) (*documents.Document, error) {
	if f.reserveError != nil {
		return nil, f.reserveError
	}

	now := time.Now().UTC()
	documentID := uuid.New()
	document := &documents.Document{
		ID:               documentID,
		UserID:           params.UserID,
		OriginalFilename: params.OriginalFilename,
		// The key scheme mirrors the repository's, so the object names its owner and its document.
		StorageKey:       "users/" + params.UserID.String() + "/" + documentID.String(),
		MIMEType:         params.MIMEType,
		FileExtension:    params.FileExtension,
		FileSizeBytes:    params.FileSizeBytes,
		UploadStatus:     "uploading",
		ProcessingStatus: "pending",
		DeletionStatus:   "active",
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	f.documents[document.ID] = document

	stored := *document

	return &stored, nil
}

func (f *fakeRepository) CompleteUpload(_ context.Context, userID, documentID uuid.UUID, fileSizeBytes int64, digest string, complete documents.CompleteUploadFunc) (bool, error) {
	document, ok := f.documents[documentID]
	if !ok || document.UserID != userID || document.UploadStatus != "uploading" {
		return false, nil
	}

	// The companion write holds no transaction here, so a failure it returns is the one a case induces.
	if complete != nil {
		if err := complete(context.Background(), nil); err != nil {
			return false, err
		}
	}

	document.UploadStatus = "uploaded"
	document.FileSizeBytes = fileSizeBytes
	document.SHA256 = digest
	document.UpdatedAt = time.Now().UTC()

	return true, nil
}

func (f *fakeRepository) MarkFailed(_ context.Context, userID, documentID uuid.UUID) (bool, error) {
	document, ok := f.documents[documentID]
	if !ok || document.UserID != userID || document.UploadStatus != "uploading" {
		return false, nil
	}

	document.UploadStatus = "failed"
	document.UpdatedAt = time.Now().UTC()

	return true, nil
}

func (f *fakeRepository) GetByID(_ context.Context, userID, documentID uuid.UUID) (*documents.Document, error) {
	document, ok := f.documents[documentID]
	if !ok || document.UserID != userID {
		return nil, fmt.Errorf("get document %s for user %s: %w", documentID, userID, documents.ErrNotFound)
	}

	stored := *document

	return &stored, nil
}

func (f *fakeRepository) ListByUser(_ context.Context, userID uuid.UUID) ([]*documents.Document, error) {
	var result []*documents.Document
	for _, doc := range f.documents {
		if doc.UserID == userID && doc.DeletionStatus == "active" {
			result = append(result, doc)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].CreatedAt.After(result[j].CreatedAt)
	})
	return result, nil
}

// fakeJobQueue is an in-memory jobQueue that records the jobs an upload enqueued and can be made to refuse one.
type fakeJobQueue struct {
	enqueued     []uuid.UUID
	enqueueError error
}

func newFakeJobQueue() *fakeJobQueue {
	return &fakeJobQueue{}
}

func (f *fakeJobQueue) Enqueue(_ context.Context, _ pgx.Tx, documentID uuid.UUID) error {
	if f.enqueueError != nil {
		return f.enqueueError
	}
	f.enqueued = append(f.enqueued, documentID)

	return nil
}

// fakeStore is an in-memory ObjectStorage that enforces the size limit and can be made to fail, so a test can induce a storage failure.
type fakeStore struct {
	objects        map[string][]byte
	deleteCalls    []string
	deleteError    error
	deleteFailures int
	maxUploadBytes int64
	putError       error
}

func newFakeStore(maxUploadBytes int64) *fakeStore {
	return &fakeStore{
		objects:        make(map[string][]byte),
		maxUploadBytes: maxUploadBytes,
	}
}

func (f *fakeStore) Put(_ context.Context, key string, contentType string, _ int64, reader io.Reader) error {
	if f.putError != nil {
		return f.putError
	}
	if reader == nil {
		return errors.New("fake store: the reader is required")
	}

	data, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	if int64(len(data)) > f.maxUploadBytes {
		return fmt.Errorf("object of %d bytes exceeds the configured limit of %d bytes: %w",
			len(data), f.maxUploadBytes, storage.ErrObjectTooLarge)
	}

	f.objects[key] = data

	return nil
}

func (f *fakeStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	object, ok := f.objects[key]
	if !ok {
		return nil, fmt.Errorf("get object: %w", storage.ErrObjectNotFound)
	}

	return io.NopCloser(bytes.NewReader(object)), nil
}

// failEveryDelete makes every delete fail with err, which is a store that never lets an orphan go.
func (f *fakeStore) failEveryDelete(err error) {
	f.deleteError = err
	f.deleteFailures = discardAttempts
}

// Delete fails the first deleteFailures attempts, so a test can drive the bounded retry without touching a real store.
func (f *fakeStore) Delete(_ context.Context, key string) error {
	f.deleteCalls = append(f.deleteCalls, key)
	if len(f.deleteCalls) <= f.deleteFailures {
		return f.deleteError
	}
	delete(f.objects, key)

	return nil
}

func (f *fakeStore) Exists(_ context.Context, key string) (bool, error) {
	_, ok := f.objects[key]

	return ok, nil
}

// disconnectingStore ends the request context after the first failed delete, which is how a client that disconnects reaches the retry loop.
type disconnectingStore struct {
	*fakeStore
	disconnect context.CancelFunc
}

func (s disconnectingStore) Delete(ctx context.Context, key string) error {
	err := s.fakeStore.Delete(ctx, key)
	if len(s.deleteCalls) == 1 {
		s.disconnect()
	}

	return err
}
