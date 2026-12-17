package http

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
)

var documentViewFields = []string{
	"id",
	"original_filename",
	"mime_type",
	"file_extension",
	"file_size_bytes",
	"sha256",
	"upload_status",
	"processing_status",
	"processing_error",
	"deletion_status",
	"completed_at",
	"created_at",
	"updated_at",
}

func TestDocumentEventsRequiresTheAPIVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    int
		body    string
	}{
		{
			name: "missing version",
			want: http.StatusBadRequest,
			body: `{"error":"missing API version header"}`,
		},
		{
			name:    "unsupported version",
			version: "2",
			want:    http.StatusNotAcceptable,
			body:    `{"error":"unsupported API version"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine := newEventTestEngine(t, newEventRepository(), eventTestEngineOptions{
				versioned:         true,
				pollInterval:      time.Hour,
				heartbeatInterval: time.Hour,
			})

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/documents/events", nil)
			if test.version != "" {
				request.Header.Set(apiVersionHeader, test.version)
			}
			engine.ServeHTTP(recorder, request)

			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}
			if got := recorder.Body.String(); got != test.body {
				t.Errorf("body = %s, want %s", got, test.body)
			}
		})
	}
}

func TestDocumentEventsStreamPersistedStateChangesScopedToOwner(t *testing.T) {
	repository := newEventRepository()
	ownerDocument := repository.add(documents.Document{
		UserID:           uploadTestUser,
		OriginalFilename: "owner.pdf",
		StorageKey:       "users/" + uploadTestUser.String() + "/secret-owner-key",
	})
	otherUser := uuid.New()
	otherDocument := repository.add(documents.Document{
		UserID:           otherUser,
		OriginalFilename: "other.pdf",
		StorageKey:       "users/" + otherUser.String() + "/secret-other-key",
		CreatedAt:        time.Now().UTC().Add(time.Minute),
	})

	engine := newEventTestEngine(t, repository, eventTestEngineOptions{
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: time.Hour,
	})

	response, _ := openEventStream(t, engine)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}
	if got := response.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type = %q, want %q", got, "text/event-stream")
	}
	if got := response.Header.Get("Cache-Control"); !strings.Contains(got, "no-cache") {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}

	reader := newSSEReader(t, response.Body)

	repository.update(ownerDocument.ID, func(document *documents.Document) {
		document.ProcessingStatus = "extracting"
	})
	repository.update(otherDocument.ID, func(document *documents.Document) {
		document.ProcessingStatus = "completed"
	})

	event, data := readSSEDocumentEvent(t, reader, 2*time.Second)
	if event != documentEventName {
		t.Errorf("event = %q, want %q", event, documentEventName)
	}
	first := decodeDocumentEvent(t, data)
	if first.ID != ownerDocument.ID.String() {
		t.Errorf("event document id = %q, want the owner's %q", first.ID, ownerDocument.ID)
	}
	if first.ID == otherDocument.ID.String() {
		t.Error("event named another user's document")
	}
	if first.ProcessingStatus != "extracting" {
		t.Errorf("processing status = %q, want extracting from persisted state", first.ProcessingStatus)
	}
	if first.ProcessingError != nil {
		t.Errorf("processing error = %+v, want none for an extracting document", first.ProcessingError)
	}
	assertDocumentEventShape(t, data, ownerDocument.StorageKey, otherDocument.StorageKey, otherDocument.ID.String())

	repository.update(ownerDocument.ID, func(document *documents.Document) {
		document.ProcessingStatus = "failed"
	})

	event, data = readSSEDocumentEvent(t, reader, 2*time.Second)
	if event != documentEventName {
		t.Errorf("event = %q, want %q", event, documentEventName)
	}
	failed := decodeDocumentEvent(t, data)
	if failed.ID != ownerDocument.ID.String() {
		t.Errorf("event document id = %q, want the owner's %q", failed.ID, ownerDocument.ID)
	}
	if failed.ProcessingStatus != "failed" {
		t.Errorf("processing status = %q, want failed from persisted state", failed.ProcessingStatus)
	}
	if failed.ProcessingError == nil {
		t.Fatal("processing error = nil, want the safe processing failure")
	}
	if failed.ProcessingError.Category != processingFailureCategory {
		t.Errorf("processing error category = %q, want %q", failed.ProcessingError.Category, processingFailureCategory)
	}
	if failed.ProcessingError.Message != processingFailureMessage {
		t.Errorf("processing error message = %q, want %q", failed.ProcessingError.Message, processingFailureMessage)
	}
	assertDocumentEventShape(t, data, ownerDocument.StorageKey, otherDocument.StorageKey, otherDocument.ID.String())
}

func TestDocumentEventsSendsHeartbeatWhileIdle(t *testing.T) {
	engine := newEventTestEngine(t, newEventRepository(), eventTestEngineOptions{
		pollInterval:      time.Hour,
		heartbeatInterval: 10 * time.Millisecond,
	})

	response, _ := openEventStream(t, engine)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	reader := newSSEReader(t, response.Body)
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case line, ok := <-reader.lines:
			if !ok {
				t.Fatal("event stream closed before a heartbeat arrived")
			}
			if line == ": heartbeat" {
				return
			}
		case <-deadline.C:
			t.Fatal("timed out waiting for a heartbeat comment")
		}
	}
}

func TestDocumentEventsReleasesResourcesOnClientDisconnect(t *testing.T) {
	repository := newEventRepository()
	finished := make(chan struct{})
	engine := newEventTestEngine(t, repository, eventTestEngineOptions{
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: time.Hour,
		onFinish: func() {
			close(finished)
		},
	})

	response, cancel := openEventStream(t, engine)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	cancel()
	_ = response.Body.Close()

	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("event handler did not return after the client disconnected")
	}

	calls := repository.listCalls.Load()
	time.Sleep(25 * time.Millisecond)
	if got := repository.listCalls.Load(); got != calls {
		t.Errorf("ListByUser calls = %d after disconnect, want the %d observed at cleanup", got, calls)
	}
}

func TestDocumentEventsStopsWhenTheShutdownContextEnds(t *testing.T) {
	finished := make(chan struct{})
	shutdownContext, cancelShutdown := context.WithCancel(context.Background())
	defer cancelShutdown()

	engine := newEventTestEngine(t, newEventRepository(), eventTestEngineOptions{
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: time.Hour,
		shutdown:          shutdownContext,
		onFinish: func() {
			close(finished)
		},
	})

	response, _ := openEventStream(t, engine)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	cancelShutdown()

	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("event handler did not return when the server shutdown context ended")
	}
}

type eventTestEngineOptions struct {
	pollInterval      time.Duration
	heartbeatInterval time.Duration
	shutdown          context.Context
	versioned         bool
	onFinish          func()
}

func newEventTestEngine(t *testing.T, repository documentRepository, options eventTestEngineOptions) *gin.Engine {
	t.Helper()

	previous := gin.Mode()
	t.Cleanup(func() { gin.SetMode(previous) })
	gin.SetMode(gin.ReleaseMode)

	service := documentService{repository: repository}
	handlers := documentHandlers{
		service:     service,
		eventStream: newDocumentEventStream(service, options.shutdown, options.pollInterval, options.heartbeatInterval),
		logger:      testLogger(t),
	}

	engine := gin.New()
	if options.versioned {
		engine.Use(apiVersion())
	}
	engine.Use(func(c *gin.Context) {
		userID := uploadTestUser.String()
		if other := c.GetHeader("X-Test-User"); other != "" {
			userID = other
		}
		c.Set(sessionKey{}, requestSession{User: identity{ID: userID}})
		c.Next()
	})
	engine.GET("/documents/events", func(c *gin.Context) {
		handlers.events(c)
		if options.onFinish != nil {
			options.onFinish()
		}
	})

	return engine
}

func openEventStream(t *testing.T, engine *gin.Engine) (*http.Response, context.CancelFunc) {
	t.Helper()

	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/documents/events", nil)
	if err != nil {
		cancel()
		t.Fatalf("http.NewRequestWithContext() error = %v", err)
	}
	request.Header.Set(apiVersionHeader, supportedAPIVersion)

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		cancel()
		t.Fatalf("GET /documents/events error = %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = response.Body.Close()
	})

	return response, cancel
}

type sseReader struct {
	lines chan string
	stop  chan struct{}
}

func newSSEReader(t *testing.T, body io.ReadCloser) *sseReader {
	t.Helper()

	reader := &sseReader{lines: make(chan string, 64), stop: make(chan struct{})}
	go func() {
		defer close(reader.lines)
		scanner := bufio.NewScanner(body)
		for scanner.Scan() {
			select {
			case reader.lines <- scanner.Text():
			case <-reader.stop:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(reader.stop)
		_ = body.Close()
	})

	return reader
}

func readSSEDocumentEvent(t *testing.T, reader *sseReader, timeout time.Duration) (string, string) {
	t.Helper()

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	var event, data string
	for {
		select {
		case line, ok := <-reader.lines:
			if !ok {
				t.Fatal("event stream closed before a document event arrived")
			}
			if line == "" {
				if event != "" || data != "" {
					return event, data
				}
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				event = value
				continue
			}
			if value, ok := strings.CutPrefix(line, "data: "); ok {
				data = value
			}
		case <-deadline.C:
			t.Fatal("timed out waiting for a document event")
			return "", ""
		}
	}
}

func waitForStreamEnd(t *testing.T, reader *sseReader, timeout time.Duration) {
	t.Helper()

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case _, ok := <-reader.lines:
			if !ok {
				return
			}
		case <-deadline.C:
			t.Fatal("event stream did not close")
		}
	}
}

func decodeDocumentEvent(t *testing.T, data string) documentView {
	t.Helper()

	var view documentView
	if err := json.Unmarshal([]byte(data), &view); err != nil {
		t.Fatalf("decode document event error = %v, body = %s", err, data)
	}

	return view
}

func assertDocumentEventShape(t *testing.T, data string, forbidden ...string) {
	t.Helper()

	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &fields); err != nil {
		t.Fatalf("decode document event fields error = %v, body = %s", err, data)
	}
	if len(fields) != len(documentViewFields) {
		t.Errorf("event fields = %d, want exactly the %d document view fields", len(fields), len(documentViewFields))
	}
	for _, field := range documentViewFields {
		if _, ok := fields[field]; !ok {
			t.Errorf("event is missing document view field %q", field)
		}
	}
	for _, field := range []string{"storage_key", "user_id", "progress", "percentage", "last_error", "error_message"} {
		if _, ok := fields[field]; ok {
			t.Errorf("event carries internal or invented field %q", field)
		}
	}
	for _, value := range forbidden {
		if value != "" && strings.Contains(data, value) {
			t.Errorf("event data carries forbidden value %q", value)
		}
	}
}

type eventRepository struct {
	mu        sync.Mutex
	documents map[uuid.UUID]*documents.Document
	listCalls atomic.Int64
}

func newEventRepository() *eventRepository {
	return &eventRepository{documents: make(map[uuid.UUID]*documents.Document)}
}

func (r *eventRepository) add(document documents.Document) documents.Document {
	r.mu.Lock()
	defer r.mu.Unlock()

	if document.ID == uuid.Nil {
		document.ID = uuid.New()
	}
	if document.UserID == uuid.Nil {
		document.UserID = uploadTestUser
	}
	now := time.Now().UTC()
	if document.CreatedAt.IsZero() {
		document.CreatedAt = now
	}
	document.UpdatedAt = now
	if document.OriginalFilename == "" {
		document.OriginalFilename = "report.pdf"
	}
	if document.StorageKey == "" {
		document.StorageKey = "users/" + document.UserID.String() + "/" + document.ID.String()
	}
	if document.MIMEType == "" {
		document.MIMEType = "application/pdf"
	}
	if document.FileExtension == "" {
		document.FileExtension = "pdf"
	}
	if document.FileSizeBytes == 0 {
		document.FileSizeBytes = 2048
	}
	if document.SHA256 == "" {
		document.SHA256 = strings.Repeat("a", 64)
	}
	if document.UploadStatus == "" {
		document.UploadStatus = "uploaded"
	}
	if document.ProcessingStatus == "" {
		document.ProcessingStatus = "pending"
	}
	if document.DeletionStatus == "" {
		document.DeletionStatus = "active"
	}

	stored := document
	r.documents[document.ID] = &stored

	return stored
}

func (r *eventRepository) update(id uuid.UUID, mutate func(*documents.Document)) {
	r.mu.Lock()
	defer r.mu.Unlock()

	document, ok := r.documents[id]
	if !ok {
		return
	}
	mutate(document)
	document.UpdatedAt = time.Now().UTC()
}

func (r *eventRepository) Reserve(context.Context, documents.ReserveParams) (*documents.Document, error) {
	return nil, errors.New("event test repository does not support Reserve")
}

func (r *eventRepository) CompleteUpload(context.Context, uuid.UUID, uuid.UUID, int64, string, documents.CompleteUploadFunc) (bool, error) {
	return false, errors.New("event test repository does not support CompleteUpload")
}

func (r *eventRepository) MarkFailed(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	return false, errors.New("event test repository does not support MarkFailed")
}

func (r *eventRepository) GetByID(_ context.Context, userID, documentID uuid.UUID) (*documents.Document, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	document, ok := r.documents[documentID]
	if !ok || document.UserID != userID {
		return nil, documents.ErrNotFound
	}
	stored := *document

	return &stored, nil
}

func (r *eventRepository) ListByUser(_ context.Context, userID uuid.UUID) ([]*documents.Document, error) {
	r.listCalls.Add(1)

	r.mu.Lock()
	defer r.mu.Unlock()

	var result []*documents.Document
	for _, document := range r.documents {
		if document.UserID == userID && document.DeletionStatus == "active" {
			stored := *document
			result = append(result, &stored)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].CreatedAt.After(result[j].CreatedAt)
	})

	return result, nil
}
