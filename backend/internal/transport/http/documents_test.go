package http

import (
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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
	"github.com/johneliud/file-ingestion-system/backend/internal/validation"
)

const unitMaxUploadBytes int64 = 32 * 1024

var (
	documentRowKey = "users/" + uploadTestUser.String() + "/11111111-1111-1111-1111-111111111111"

	uploadTestUser = uuid.New()
)

func TestCreateDocumentStoresAPDFUpload(t *testing.T) {
	const filename = "quarterly-report.pdf"
	content := pdfUpload()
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
	if created.FileExtension != validation.ExtensionPDF {
		t.Errorf("extension = %q, want %q", created.FileExtension, validation.ExtensionPDF)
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
}

func TestCreateDocumentQueuesAProcessingJob(t *testing.T) {
	engine, repository, queue, store := newUploadTestEngine(t)

	recorder := serveUpload(t, engine, uploadRequest(t, "quarterly-report.pdf", pdfUpload()))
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
	if len(queue.enqueued) != 1 {
		t.Fatalf("enqueued jobs = %v, want exactly one for an accepted upload", queue.enqueued)
	}
	if queue.enqueued[0] != documentID {
		t.Errorf("enqueued job names document %s, want %s", queue.enqueued[0], documentID)
	}
	if len(store.objects) != 1 {
		t.Errorf("stored objects = %d, want the one the upload wrote", len(store.objects))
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
			filename: "empty.pdf",
			content:  nil,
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

			if len(repository.documents) != 0 {
				t.Errorf("rows = %d, want none for an upload rejected before the reservation", len(repository.documents))
			}
			if len(store.objects) != 0 {
				t.Errorf("objects = %d, want none", len(store.objects))
			}
		})
	}
}

func TestCreateDocumentRejectsAnInvalidPDF(t *testing.T) {
	engine, repository, _, store := newUploadTestEngine(t)

	recorder := serveUpload(t, engine, uploadRequest(t, "broken.pdf", invalidPDFUpload()))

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

func TestCreateDocumentRejectsFormerlySupportedExtensions(t *testing.T) {
	uploads := []struct {
		filename string
		content  []byte
	}{
		{"report.docx", []byte("PK\x03\x04 a document package")},
		{"report.xlsx", []byte("PK\x03\x04 a spreadsheet package")},
		{"report.pptx", []byte("PK\x03\x04 a presentation package")},
		{"report.txt", []byte("plain text content that carries no magic bytes\n")},
	}

	for _, upload := range uploads {
		t.Run(upload.filename, func(t *testing.T) {
			engine, repository, queue, store := newUploadTestEngine(t)

			recorder := serveUpload(t, engine, uploadRequest(t, upload.filename, upload.content))
			if recorder.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnsupportedMediaType, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"unsupported file type"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}

			if len(repository.documents) != 0 {
				t.Errorf("rows = %d, want none for an upload rejected before the reservation", len(repository.documents))
			}
			if len(store.objects) != 0 {
				t.Errorf("objects = %d, want none", len(store.objects))
			}
			if len(queue.enqueued) != 0 {
				t.Errorf("enqueued jobs = %v, want none", queue.enqueued)
			}
		})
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
	request := uploadRequest(t, "broken.pdf", invalidPDFUpload()).WithContext(ctx)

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

	recorder := serveUpload(t, engine, uploadRequest(t, "broken.pdf", invalidPDFUpload()))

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

func TestDeleteDocumentRequestsDeletionForEligibleOwnedDocuments(t *testing.T) {
	completedAt := time.Now().UTC().Add(-time.Hour)

	tests := []struct {
		name             string
		uploadStatus     string
		processingStatus string
		completedAt      *time.Time
	}{
		{
			name:             "an uploaded completed document",
			uploadStatus:     "uploaded",
			processingStatus: "completed",
			completedAt:      &completedAt,
		},
		{
			name:             "a failed upload",
			uploadStatus:     "failed",
			processingStatus: "pending",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, repository, _, _ := newUploadTestEngine(t)
			seeded := seedDocument(t, repository, documents.Document{
				OriginalFilename: "report.pdf",
				FileExtension:    "pdf",
				UploadStatus:     test.uploadStatus,
				ProcessingStatus: test.processingStatus,
				CompletedAt:      test.completedAt,
			})

			recorder := serveDocumentDeleteAs(t, engine, uploadTestUser.String(), seeded.ID.String())
			if recorder.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusAccepted, recorder.Body.String())
			}
			if body := recorder.Body.String(); body != "" {
				t.Errorf("body = %q, want no content", body)
			}

			stored := repository.documents[seeded.ID]
			if stored.DeletionStatus != "deleting" {
				t.Errorf("deletion status = %q, want deleting", stored.DeletionStatus)
			}
			if stored.UploadStatus != test.uploadStatus {
				t.Errorf("upload status = %q, want it left %q", stored.UploadStatus, test.uploadStatus)
			}
			if stored.ProcessingStatus != test.processingStatus {
				t.Errorf("processing status = %q, want it left %q", stored.ProcessingStatus, test.processingStatus)
			}
			if test.completedAt != nil && (stored.CompletedAt == nil || !stored.CompletedAt.Equal(*test.completedAt)) {
				t.Errorf("completed_at = %v, want it left %v", stored.CompletedAt, *test.completedAt)
			}

			repeated := serveDocumentDeleteAs(t, engine, uploadTestUser.String(), seeded.ID.String())
			if repeated.Code != http.StatusAccepted {
				t.Fatalf("repeated status = %d, want %d, body = %s", repeated.Code, http.StatusAccepted, repeated.Body.String())
			}
			if repeated.Body.String() != "" {
				t.Errorf("repeated body = %q, want no content", repeated.Body.String())
			}

			read := serveSeedDocumentRead(t, engine, seeded.ID.String())
			if read.Code != http.StatusOK {
				t.Fatalf("read status = %d, want %d, body = %s", read.Code, http.StatusOK, read.Body.String())
			}
			var view documentView
			decodeRegistrationResponse(t, strings.NewReader(read.Body.String()), &view)
			if view.DeletionStatus != "deleting" || view.UploadStatus != test.uploadStatus || view.ProcessingStatus != test.processingStatus {
				t.Errorf("read lifecycles = (%q, %q, %q), want (deleting, %q, %q)",
					view.DeletionStatus, view.UploadStatus, view.ProcessingStatus, test.uploadStatus, test.processingStatus)
			}

			listed := serveDocumentListAs(t, engine, uploadTestUser.String())
			if listed.Code != http.StatusOK {
				t.Fatalf("list status = %d, want %d, body = %s", listed.Code, http.StatusOK, listed.Body.String())
			}
			if got, want := listed.Body.String(), `{"documents":[]}`; got != want {
				t.Errorf("list body = %s, want %s", got, want)
			}
		})
	}
}

func TestDeleteDocumentAnswersUnknownAndOtherUsersDocumentsNotFound(t *testing.T) {
	engine, repository, _, _ := newUploadTestEngine(t)
	otherDocument := seedDocument(t, repository, documents.Document{
		UserID:           uuid.New(),
		OriginalFilename: "other.pdf",
		FileExtension:    "pdf",
		UploadStatus:     "uploaded",
		ProcessingStatus: "pending",
	})

	cases := []struct {
		name       string
		documentID string
	}{
		{name: "another user's document", documentID: otherDocument.ID.String()},
		{name: "an unknown document", documentID: uuid.NewString()},
		{name: "an id that is not a uuid", documentID: "not-a-uuid"},
		{name: "the nil uuid", documentID: uuid.Nil.String()},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			recorder := serveDocumentDeleteAs(t, engine, uploadTestUser.String(), test.documentID)
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNotFound, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"document not found"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		})
	}

	if otherDocument.DeletionStatus != "active" {
		t.Errorf("another user's document deletion status = %q, want it left active", otherDocument.DeletionStatus)
	}
}

func TestDeleteDocumentRejectsAnUploadingDocument(t *testing.T) {
	engine, repository, _, _ := newUploadTestEngine(t)
	seeded := seedDocument(t, repository, documents.Document{
		OriginalFilename: "uploading.pdf",
		FileExtension:    "pdf",
		UploadStatus:     "uploading",
		ProcessingStatus: "pending",
	})

	recorder := serveDocumentDeleteAs(t, engine, uploadTestUser.String(), seeded.ID.String())
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusConflict, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"document upload is still in progress"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}

	stored := repository.documents[seeded.ID]
	if stored.UploadStatus != "uploading" || stored.ProcessingStatus != "pending" || stored.DeletionStatus != "active" {
		t.Errorf("stored lifecycles = (%q, %q, %q), want (uploading, pending, active)",
			stored.UploadStatus, stored.ProcessingStatus, stored.DeletionStatus)
	}
	if len(repository.documents) != 1 {
		t.Errorf("document rows = %d, want 1", len(repository.documents))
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

func assertNoInternalDetail(t *testing.T, body string) {
	t.Helper()

	for _, forbidden := range []string{"users/", "last_error", "error_message", "openrouter", "provider", "goroutine", "stack"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("body = %s, must not carry %q", body, forbidden)
		}
	}
}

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

func newUploadTestEngine(t *testing.T) (*gin.Engine, *fakeRepository, *fakeJobQueue, *fakeStore) {
	t.Helper()

	store := newFakeStore(unitMaxUploadBytes)
	engine, repository, queue, _ := newUploadTestEngineOver(t, store)

	return engine, repository, queue, store
}

func newUploadTestEngineOver(t *testing.T, store storage.ObjectStorage) (*gin.Engine, *fakeRepository, *fakeJobQueue, *fakeSummaryRepository) {
	t.Helper()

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
	engine.DELETE("/documents/:id", handlers.requestDeletion)
	engine.GET("/documents/:id/summary", handlers.readSummary)
	engine.GET("/documents/:id/summary/download", handlers.downloadSummary)

	return engine, repository, queue, summaries
}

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

type uploadPart struct {
	name     string
	filename string
	content  []byte
}

func uploadRequest(t *testing.T, filename string, content []byte) *http.Request {
	t.Helper()

	return uploadRequestWithParts(t, []uploadPart{{name: fileField, filename: filename, content: content}})
}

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

type hiddenLengthBody struct {
	reader io.Reader
}

func (h hiddenLengthBody) Read(p []byte) (int, error) {
	return h.reader.Read(p)
}

func withoutContentLength(request *http.Request) *http.Request {
	request.Body = io.NopCloser(hiddenLengthBody{reader: request.Body})
	request.ContentLength = -1

	return request
}

func serveUpload(t *testing.T, engine *gin.Engine, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()

	return serveRequest(engine, request)
}

func serveRequest(engine *gin.Engine, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	return recorder
}

func serveSeedDocumentRead(t *testing.T, engine *gin.Engine, documentID string) *httptest.ResponseRecorder {
	t.Helper()

	return serveDocumentReadAs(t, engine, uploadTestUser.String(), documentID)
}

func serveDocumentReadAs(t *testing.T, engine *gin.Engine, userID, documentID string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/documents/"+documentID, nil)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set("X-Test-User", userID)
	engine.ServeHTTP(recorder, request)

	return recorder
}

func serveDocumentListAs(t *testing.T, engine *gin.Engine, userID string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/documents", nil)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set("X-Test-User", userID)
	engine.ServeHTTP(recorder, request)

	return recorder
}

func serveDocumentDeleteAs(t *testing.T, engine *gin.Engine, userID, documentID string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/documents/"+documentID, nil)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set("X-Test-User", userID)
	engine.ServeHTTP(recorder, request)

	return recorder
}

func pdfUpload() []byte {
	return []byte("%PDF-1.7\n" +
		"1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"xref\n0 2\ntrailer<</Size 2/Root 1 0 R>>\n" +
		"startxref\n123\n%%EOF\n")
}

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

func invalidPDFUpload() []byte {
	return []byte("%PDF-1.7\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n")
}

func TestDeleteDocumentRouteRequiresAuthenticationVersionAndCSRF(t *testing.T) {
	engine, pool, repository := newDocumentDeletionTestEngine(t)
	userIDText, cookie := registerAndLogin(t, engine, "delete.route@example.com")
	userID, err := uuid.Parse(userIDText)
	if err != nil {
		t.Fatalf("parse user id error = %v", err)
	}
	document := seedUploadedDocument(t, repository, userID, "report.pdf")
	token := csrfToken(t, engine, cookie)

	tests := []struct {
		name    string
		cookie  *http.Cookie
		version string
		token   string
		want    int
		body    string
	}{
		{
			name:    "no session",
			version: supportedAPIVersion,
			want:    http.StatusUnauthorized,
			body:    `{"error":"authentication required"}`,
		},
		{
			name:   "missing API version",
			cookie: cookie,
			token:  token,
			want:   http.StatusBadRequest,
			body:   `{"error":"missing API version header"}`,
		},
		{
			name:    "unsupported API version",
			cookie:  cookie,
			version: "2",
			token:   token,
			want:    http.StatusNotAcceptable,
			body:    `{"error":"unsupported API version"}`,
		},
		{
			name:    "missing CSRF token",
			cookie:  cookie,
			version: supportedAPIVersion,
			want:    http.StatusForbidden,
			body:    `{"error":"request rejected"}`,
		},
		{
			name:    "invalid CSRF token",
			cookie:  cookie,
			version: supportedAPIVersion,
			token:   "not-the-issued-token",
			want:    http.StatusForbidden,
			body:    `{"error":"request rejected"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := serveDocumentDeleteWithSession(t, engine, test.cookie, document.ID.String(), test.version, test.token)
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}
			if got := recorder.Body.String(); got != test.body {
				t.Errorf("body = %s, want %s", got, test.body)
			}
		})
	}

	stored, err := repository.GetByID(context.Background(), userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after rejected requests error = %v", err)
	}
	if stored.DeletionStatus != "active" {
		t.Errorf("deletion status = %q, want active after rejected requests", stored.DeletionStatus)
	}
	if keys := cleanupJobKeys(t, pool, document.ID); len(keys) != 0 {
		t.Errorf("cleanup jobs = %v, want none after rejected requests", keys)
	}

	accepted := serveDocumentDeleteWithSession(t, engine, cookie, document.ID.String(), supportedAPIVersion, token)
	if accepted.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d, body = %s", accepted.Code, http.StatusAccepted, accepted.Body.String())
	}
	if accepted.Body.String() != "" {
		t.Errorf("body = %q, want no content", accepted.Body.String())
	}

	stored, err = repository.GetByID(context.Background(), userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after accepted deletion error = %v", err)
	}
	if stored.DeletionStatus != "deleting" {
		t.Errorf("deletion status = %q, want deleting", stored.DeletionStatus)
	}
	if stored.UploadStatus != "uploaded" || stored.ProcessingStatus != "pending" {
		t.Errorf("stored lifecycles = (%q, %q), want (uploaded, pending)", stored.UploadStatus, stored.ProcessingStatus)
	}
	keys := cleanupJobKeys(t, pool, document.ID)
	if len(keys) != 1 || keys[0] != document.StorageKey {
		t.Errorf("cleanup job keys = %v, want [%q]", keys, document.StorageKey)
	}

	repeated := serveDocumentDeleteWithSession(t, engine, cookie, document.ID.String(), supportedAPIVersion, token)
	if repeated.Code != http.StatusAccepted {
		t.Fatalf("repeated status = %d, want %d, body = %s", repeated.Code, http.StatusAccepted, repeated.Body.String())
	}
	if keys := cleanupJobKeys(t, pool, document.ID); len(keys) != 1 {
		t.Errorf("cleanup job keys = %v after repeat, want exactly one", keys)
	}

	read := serveDocumentReadWithSession(engine, cookie, document.ID.String())
	if read.Code != http.StatusOK {
		t.Fatalf("read status = %d, want %d, body = %s", read.Code, http.StatusOK, read.Body.String())
	}
	var view documentView
	decodeRegistrationResponse(t, strings.NewReader(read.Body.String()), &view)
	if view.DeletionStatus != "deleting" || view.UploadStatus != "uploaded" || view.ProcessingStatus != "pending" {
		t.Errorf("read lifecycles = (%q, %q, %q), want (deleting, uploaded, pending)",
			view.DeletionStatus, view.UploadStatus, view.ProcessingStatus)
	}

	listed := serveDocumentListWithSession(engine, cookie, supportedAPIVersion)
	if listed.Code != http.StatusOK {
		t.Fatalf("list status = %d, want %d, body = %s", listed.Code, http.StatusOK, listed.Body.String())
	}
	if got, want := listed.Body.String(), `{"documents":[]}`; got != want {
		t.Errorf("list body = %s, want %s", got, want)
	}
}

func TestDeleteDocumentRouteScopesOwnershipAndKeepsStatuses(t *testing.T) {
	engine, pool, repository := newDocumentDeletionTestEngine(t)
	ownerIDText, ownerCookie := registerAndLogin(t, engine, "delete.owner@example.com")
	_, otherCookie := registerAndLogin(t, engine, "delete.other@example.com")
	ownerID, err := uuid.Parse(ownerIDText)
	if err != nil {
		t.Fatalf("parse owner id error = %v", err)
	}
	document := seedUploadedDocument(t, repository, ownerID, "owned.pdf")
	completedAt := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(context.Background(),
		"UPDATE documents SET processing_status = 'completed', completed_at = $2, updated_at = now() WHERE id = $1",
		document.ID, completedAt); err != nil {
		t.Fatalf("seed completed document error = %v", err)
	}
	ownerToken := csrfToken(t, engine, ownerCookie)
	otherToken := csrfToken(t, engine, otherCookie)

	for _, test := range []struct {
		name       string
		cookie     *http.Cookie
		token      string
		documentID string
	}{
		{name: "another user's document", cookie: otherCookie, token: otherToken, documentID: document.ID.String()},
		{name: "an unknown document", cookie: ownerCookie, token: ownerToken, documentID: uuid.NewString()},
		{name: "the nil uuid", cookie: ownerCookie, token: ownerToken, documentID: uuid.Nil.String()},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := serveDocumentDeleteWithSession(t, engine, test.cookie, test.documentID, supportedAPIVersion, test.token)
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNotFound, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"document not found"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		})
	}

	stored, err := repository.GetByID(context.Background(), ownerID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after refused requests error = %v", err)
	}
	if stored.DeletionStatus != "active" || stored.UploadStatus != "uploaded" || stored.ProcessingStatus != "completed" {
		t.Errorf("stored lifecycles = (%q, %q, %q), want (active, uploaded, completed)",
			stored.DeletionStatus, stored.UploadStatus, stored.ProcessingStatus)
	}
	if stored.CompletedAt == nil || !stored.CompletedAt.Equal(completedAt) {
		t.Errorf("completed_at = %v, want %v left untouched", stored.CompletedAt, completedAt)
	}
	if keys := cleanupJobKeys(t, pool, document.ID); len(keys) != 0 {
		t.Errorf("cleanup jobs = %v, want none after refused requests", keys)
	}

	accepted := serveDocumentDeleteWithSession(t, engine, ownerCookie, document.ID.String(), supportedAPIVersion, ownerToken)
	if accepted.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d, body = %s", accepted.Code, http.StatusAccepted, accepted.Body.String())
	}
	stored, err = repository.GetByID(context.Background(), ownerID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after accepted deletion error = %v", err)
	}
	if stored.DeletionStatus != "deleting" || stored.UploadStatus != "uploaded" || stored.ProcessingStatus != "completed" {
		t.Errorf("stored lifecycles = (%q, %q, %q), want (deleting, uploaded, completed)",
			stored.DeletionStatus, stored.UploadStatus, stored.ProcessingStatus)
	}
	if stored.CompletedAt == nil || !stored.CompletedAt.Equal(completedAt) {
		t.Errorf("completed_at = %v, want %v left untouched", stored.CompletedAt, completedAt)
	}
	if keys := cleanupJobKeys(t, pool, document.ID); len(keys) != 1 || keys[0] != document.StorageKey {
		t.Errorf("cleanup job keys = %v, want [%q]", keys, document.StorageKey)
	}
}

func TestDeleteDocumentRouteRejectsAnUploadingDocument(t *testing.T) {
	engine, pool, repository := newDocumentDeletionTestEngine(t)
	userIDText, cookie := registerAndLogin(t, engine, "delete.uploading@example.com")
	userID, err := uuid.Parse(userIDText)
	if err != nil {
		t.Fatalf("parse user id error = %v", err)
	}
	document, err := repository.Reserve(context.Background(), documents.ReserveParams{
		UserID:           userID,
		OriginalFilename: "uploading.pdf",
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    2048,
		SHA256:           "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	token := csrfToken(t, engine, cookie)

	recorder := serveDocumentDeleteWithSession(t, engine, cookie, document.ID.String(), supportedAPIVersion, token)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusConflict, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"document upload is still in progress"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}

	stored, err := repository.GetByID(context.Background(), userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after rejected deletion error = %v", err)
	}
	if stored.DeletionStatus != "active" || stored.UploadStatus != "uploading" || stored.ProcessingStatus != "pending" {
		t.Errorf("stored lifecycles = (%q, %q, %q), want (active, uploading, pending)",
			stored.DeletionStatus, stored.UploadStatus, stored.ProcessingStatus)
	}
	if keys := cleanupJobKeys(t, pool, document.ID); len(keys) != 0 {
		t.Errorf("cleanup jobs = %v, want none after rejected deletion", keys)
	}
}

func newDocumentDeletionTestEngine(t *testing.T) (*gin.Engine, *pgxpool.Pool, *documents.Repository) {
	t.Helper()

	_, pool, authenticator := newLoginTestEngine(t)

	repository, err := documents.NewRepository(pool)
	if err != nil {
		t.Fatalf("documents.NewRepository() error = %v", err)
	}
	jobRepository, err := jobs.NewRepository(pool, jobs.Options{
		MaxAttempts:      3,
		LeaseDuration:    2 * time.Minute,
		FirstRetryDelay:  30 * time.Second,
		SecondRetryDelay: 2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("jobs.NewRepository() error = %v", err)
	}
	summaryRepository, err := summaries.NewRepository(pool)
	if err != nil {
		t.Fatalf("summaries.NewRepository() error = %v", err)
	}

	engine := newEngine(testConfig(t), testLogger(t), func(context.Context) error { return nil },
		authenticator, repository, jobRepository, newFakeStore(unitMaxUploadBytes), summaryRepository)

	return engine, pool, repository
}

func seedUploadedDocument(t *testing.T, repository *documents.Repository, userID uuid.UUID, filename string) *documents.Document {
	t.Helper()

	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	ctx := context.Background()
	document, err := repository.Reserve(ctx, documents.ReserveParams{
		UserID:           userID,
		OriginalFilename: filename,
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    2048,
		SHA256:           digest,
	})
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}
	applied, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, digest)
	if err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if !applied {
		t.Fatal("MarkUploaded() = false, want the upload settled")
	}

	return document
}

func cleanupJobKeys(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) []string {
	t.Helper()

	rows, err := pool.Query(context.Background(),
		"SELECT storage_key FROM document_cleanup_jobs WHERE document_id = $1 ORDER BY created_at", documentID)
	if err != nil {
		t.Fatalf("query cleanup jobs error = %v", err)
	}
	defer rows.Close()

	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan cleanup job error = %v", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate cleanup jobs error = %v", err)
	}

	return keys
}

func serveDocumentDeleteWithSession(t *testing.T, engine *gin.Engine, cookie *http.Cookie, documentID, version, token string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/documents/"+documentID, nil)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	if version != "" {
		request.Header.Set(apiVersionHeader, version)
	}
	if token != "" {
		request.Header.Set(csrfTokenHeader, token)
	}
	engine.ServeHTTP(recorder, request)

	return recorder
}

func serveDocumentReadWithSession(engine *gin.Engine, cookie *http.Cookie, documentID string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/documents/"+documentID, nil)
	request.AddCookie(cookie)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(recorder, request)

	return recorder
}

func serveDocumentListWithSession(engine *gin.Engine, cookie *http.Cookie, version string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/documents", nil)
	request.AddCookie(cookie)
	request.Header.Set(apiVersionHeader, version)
	engine.ServeHTTP(recorder, request)

	return recorder
}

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

func (f *fakeRepository) RequestDeletion(_ context.Context, userID, documentID uuid.UUID) (bool, error) {
	document, ok := f.documents[documentID]
	if !ok || document.UserID != userID {
		return false, fmt.Errorf("request deletion of document %s: %w", documentID, documents.ErrNotFound)
	}
	if document.DeletionStatus == "deleting" {
		return false, nil
	}
	if document.UploadStatus == "uploading" {
		return false, documents.ErrUploadInProgress
	}
	if document.DeletionStatus != "active" || (document.UploadStatus != "uploaded" && document.UploadStatus != "failed") {
		return false, errors.New("request deletion: unexpected document lifecycle")
	}

	document.DeletionStatus = "deleting"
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

func (f *fakeStore) failEveryDelete(err error) {
	f.deleteError = err
	f.deleteFailures = discardAttempts
}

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
