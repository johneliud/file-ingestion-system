package http

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/validation"
)

// fileField is the multipart field an upload must use, and documentIDParam names one document in the route.
const (
	fileField       = "file"
	documentIDParam = "id"
)

// reservedFileSizeBytes is the size a reserved row carries before the stream is measured, because the size is unknown up front and the column forbids zero.
const reservedFileSizeBytes int64 = 1

const (
	// discardAttempts bounds how often a failed upload retries the delete of the object it left behind.
	discardAttempts = 3

	// discardDelay is the pause between two delete attempts.
	discardDelay = 20 * time.Millisecond
)

// errMultipleParts reports a request that carried more than the one file part the upload rules allow.
var errMultipleParts = errors.New("the request must carry exactly one file part")

// documentDependencies are the collaborators the document routes need: the document repository, the object store, the processing job queue, the stored summaries, and the limit the upload enforces.
type documentDependencies struct {
	repository             documentRepository
	jobs                   jobQueue
	store                  storage.ObjectStorage
	summaries              summaryRepository
	maxUploadBytes         int64
	streamShutdown         context.Context
	eventPollInterval      time.Duration
	eventHeartbeatInterval time.Duration
}

// mountDocumentRoutes registers the document routes on the versioned group, where the version and CSRF guards already run and requireAuth guards every route.
func (d documentDependencies) mountDocumentRoutes(routes *gin.RouterGroup, authenticator *auth.Authenticator, logger *slog.Logger) {
	service := newDocumentService(d.repository, d.store, d.jobs, d.maxUploadBytes)
	handlers := documentHandlers{
		service:     service,
		summaries:   newSummaryService(service, d.summaries),
		eventStream: newDocumentEventStream(service, d.streamShutdown, d.eventPollInterval, d.eventHeartbeatInterval),
		logger:      logger,
	}

	documentRoutes := routes.Group("/documents", requireAuth(authenticator))
	documentRoutes.POST("", handlers.create)
	documentRoutes.GET("", handlers.list)
	documentRoutes.GET("/events", handlers.events)
	documentRoutes.GET("/:id", handlers.read)
	documentRoutes.GET("/:id/summary", handlers.readSummary)
	documentRoutes.GET("/:id/summary/download", handlers.downloadSummary)
}

// documentRepository is the slice of the documents repository the upload flow needs, so the flow can be exercised without a database.
type documentRepository interface {
	Reserve(ctx context.Context, params documents.ReserveParams) (*documents.Document, error)
	CompleteUpload(ctx context.Context, userID, documentID uuid.UUID, fileSizeBytes int64, digest string, complete documents.CompleteUploadFunc) (bool, error)
	MarkFailed(ctx context.Context, userID, documentID uuid.UUID) (bool, error)
	GetByID(ctx context.Context, userID, documentID uuid.UUID) (*documents.Document, error)
	ListByUser(ctx context.Context, userID uuid.UUID) ([]*documents.Document, error)
}

// jobQueue is the slice of the jobs repository the upload flow needs, so the flow can be exercised without a database.
type jobQueue interface {
	Enqueue(ctx context.Context, tx pgx.Tx, documentID uuid.UUID) error
}

// documentService owns the upload flow: validate the content, reserve the row, stream the object, verify what was stored, and settle the row whatever happens.
type documentService struct {
	repository documentRepository
	store      storage.ObjectStorage
	jobs       jobQueue
	inspect    validation.Validator
}

// newDocumentService builds the application layer the document routes delegate to.
func newDocumentService(repository documentRepository, store storage.ObjectStorage, jobs jobQueue, maxUploadBytes int64) documentService {
	return documentService{
		repository: repository,
		store:      store,
		jobs:       jobs,
		inspect:    validation.New(maxUploadBytes),
	}
}

// Upload stores one validated upload for userID. A failure at any step removes the object it may have written and marks the row failed, so no record implies a stored file that does not exist.
func (s documentService) Upload(ctx context.Context, userID uuid.UUID, upload filePart) (*documents.Document, error) {
	inspection, err := validation.Check(upload.filename, upload.content)
	if err != nil {
		return nil, err
	}

	document, err := s.repository.Reserve(ctx, documents.ReserveParams{
		UserID:           userID,
		OriginalFilename: upload.filename,
		MIMEType:         inspection.MediaType,
		FileExtension:    inspection.Extension,
		FileSizeBytes:    reservedFileSizeBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("reserve document: %w", err)
	}

	digest, size, err := s.stream(ctx, document, inspection)
	if err == nil {
		err = upload.onlyPart()
	}
	if err == nil {
		err = s.inspect.VerifyStored(ctx, s.store, document.StorageKey, inspection.Extension, digest)
	}
	if err == nil {
		var applied bool
		applied, err = s.repository.CompleteUpload(ctx, userID, document.ID, size, digest, s.enqueueProcessing(document))
		if err == nil && !applied {
			err = errors.New("another pass already settled the upload")
		}
	}
	if err != nil {
		return nil, s.abandon(ctx, document, err)
	}

	return s.repository.GetByID(ctx, userID, document.ID)
}

// enqueueProcessing returns the companion write that queues a processing job for an accepted upload.
func (s documentService) enqueueProcessing(document *documents.Document) documents.CompleteUploadFunc {
	return func(ctx context.Context, tx pgx.Tx) error {
		return s.jobs.Enqueue(ctx, tx, document.ID)
	}
}

// Get returns the stored document with id when it belongs to userID, and documents.ErrNotFound otherwise.
func (s documentService) Get(ctx context.Context, userID, documentID uuid.UUID) (*documents.Document, error) {
	return s.repository.GetByID(ctx, userID, documentID)
}

// List returns all documents belonging to userID with deletion_status = 'active', ordered newest first.
func (s documentService) List(ctx context.Context, userID uuid.UUID) ([]*documents.Document, error) {
	return s.repository.ListByUser(ctx, userID)
}

// stream writes the inspected content straight into the store, hashing every byte as it passes, and returns the digest and the number of bytes stored.
func (s documentService) stream(ctx context.Context, document *documents.Document, inspection validation.Inspection) (string, int64, error) {
	hashed := validation.NewHashReader(inspection.Content)
	counted := &countingReader{source: hashed}

	// The size is unknown up front, so the limit is enforced while reading and never from metadata the client sent.
	if err := s.store.Put(ctx, document.StorageKey, inspection.MediaType, storage.UnknownSize, counted); err != nil {
		return "", 0, err
	}

	return hashed.Sum(), counted.count, nil
}

// abandon deletes the object a failed upload left behind and marks its row failed; a delete that keeps failing leaves the row uploading so the recovery pass still reconciles it.
func (s documentService) abandon(ctx context.Context, document *documents.Document, cause error) error {
	if err := discardObject(ctx, s.store, document.StorageKey); err != nil {
		return errors.Join(cause, fmt.Errorf("delete object of document %s: %w", document.ID, err))
	}
	if _, err := s.repository.MarkFailed(ctx, document.UserID, document.ID); err != nil {
		return errors.Join(cause, fmt.Errorf("mark document %s failed: %w", document.ID, err))
	}

	return cause
}

// discardObject removes the object of a failed upload, retrying a bounded number of times because a transient store failure must not leave an orphan behind.
func discardObject(ctx context.Context, store storage.ObjectStorage, key string) error {
	var err error
	for attempt := 1; ; attempt++ {
		if err = store.Delete(ctx, key); err == nil {
			return nil
		}
		if attempt >= discardAttempts {
			return err
		}

		select {
		case <-ctx.Done():
			return err
		case <-time.After(discardDelay):
		}
	}
}

// countingReader counts the bytes read through it, which is the size the stored object is recorded with.
type countingReader struct {
	source io.Reader
	count  int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	read, err := c.source.Read(p)
	c.count += int64(read)

	return read, err
}

// filePart is the single file part of a multipart request, with the reader that can prove no other part followed it.
type filePart struct {
	filename string
	content  io.Reader
	parts    *multipart.Reader
}

// onlyPart reports whether the file part was the only part of the request, which the upload rules require.
func (f filePart) onlyPart() error {
	if _, err := f.parts.NextPart(); !errors.Is(err, io.EOF) {
		return errMultipleParts
	}

	return nil
}

// openFilePart reads the one file part of a multipart request and hands back its sanitized display filename with the stream that continues to the end of the part.
func openFilePart(c *gin.Context) (filePart, error) {
	parts, err := c.Request.MultipartReader()
	if err != nil {
		return filePart{}, fmt.Errorf("read the multipart request body: %w", err)
	}

	part, err := parts.NextPart()
	if err != nil {
		return filePart{}, fmt.Errorf("read the first part of the request: %w", err)
	}
	if part.FormName() != fileField {
		return filePart{}, fmt.Errorf("the first part is named %q, want %q", part.FormName(), fileField)
	}

	filename, err := validation.SanitizeFilename(part.FileName())
	if err != nil {
		return filePart{}, fmt.Errorf("read the filename of the file part: %w", err)
	}

	return filePart{filename: filename, content: part, parts: parts}, nil
}

// documentHandlers serve the document routes and delegate the upload flow and the summary reads to the services.
type documentHandlers struct {
	service     documentService
	summaries   summaryService
	eventStream documentEventStream
	logger      *slog.Logger
}

// create stores the file part of an authenticated upload request.
func (h documentHandlers) create(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	upload, err := openFilePart(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid upload request"})
		return
	}

	document, err := h.service.Upload(c.Request.Context(), userID, upload)
	if err != nil {
		writeDocumentFailure(c, h.logger, err)
		return
	}

	c.JSON(http.StatusCreated, newDocumentView(document))
}

// read answers the owner's own document, and answers another user's document the same way a missing one is answered.
func (h documentHandlers) read(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	documentID, err := uuid.Parse(c.Param(documentIDParam))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "document not found"})
		return
	}

	document, err := h.service.Get(c.Request.Context(), userID, documentID)
	if err != nil {
		writeDocumentFailure(c, h.logger, err)
		return
	}

	c.JSON(http.StatusOK, newDocumentView(document))
}

// list answers the owner's documents with deletion_status = 'active', ordered newest first.
func (h documentHandlers) list(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	listed, err := h.service.List(c.Request.Context(), userID)
	if err != nil {
		writeDocumentFailure(c, h.logger, err)
		return
	}

	views := make([]documentView, len(listed))
	for i, document := range listed {
		views[i] = newDocumentView(document)
	}

	c.JSON(http.StatusOK, gin.H{"documents": views})
}

// writeDocumentFailure answers a document failure with its documented status code and no internal detail, and keeps the failure an operator has to see in the log line.
func writeDocumentFailure(c *gin.Context, logger *slog.Logger, err error) {
	switch {
	case errors.Is(err, validation.ErrUnsupportedExtension):
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "unsupported file type"})
	case errors.Is(err, errMultipleParts):
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid upload request"})
	case errors.Is(err, storage.ErrObjectTooLarge), errors.Is(err, validation.ErrTooLarge):
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "upload exceeds the size limit"})
	case errors.Is(err, documents.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "document not found"})
	case errors.Is(err, validation.ErrEmptyContent), errors.Is(err, validation.ErrContentMismatch),
		errors.Is(err, validation.ErrInvalidPDF):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid upload content"})
	default:
		logger.Error("document request failed", "error", loggableError(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
	}
}

// loggableError maps the detail a database error carries onto a keyless message, because a constraint message can name the storage key.
func loggableError(err error) error {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return err
	}
	if code := sqlState(pgErr.Code); code != "" {
		return fmt.Errorf("database error (SQLSTATE %s)", code)
	}

	return errors.New("database error")
}

// sqlState returns code when it is a well-formed SQLSTATE, so untrusted server text cannot reach a log line.
func sqlState(code string) string {
	if len(code) != 5 {
		return ""
	}
	for _, character := range code {
		if (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
			return ""
		}
	}

	return code
}

// currentUserID reads the uuid of the authenticated user the request identity carries.
func currentUserID(c *gin.Context) (uuid.UUID, bool) {
	user, ok := CurrentUser(c)
	if !ok {
		return uuid.Nil, false
	}

	switch id := user.ID.(type) {
	case string:
		parsed, err := uuid.Parse(id)
		return parsed, err == nil
	case uuid.UUID:
		return id, true
	default:
		return uuid.Nil, false
	}
}

// documentView is the document metadata an owner may read; the opaque storage key never leaves the server.
type documentView struct {
	ID               string               `json:"id"`
	OriginalFilename string               `json:"original_filename"`
	MIMEType         string               `json:"mime_type"`
	FileExtension    string               `json:"file_extension"`
	FileSizeBytes    int64                `json:"file_size_bytes"`
	SHA256           string               `json:"sha256"`
	UploadStatus     string               `json:"upload_status"`
	ProcessingStatus string               `json:"processing_status"`
	ProcessingError  *processingErrorView `json:"processing_error"`
	DeletionStatus   string               `json:"deletion_status"`
	CompletedAt      *time.Time           `json:"completed_at"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
}

// newDocumentView projects a stored document row onto the metadata its owner may read.
func newDocumentView(document *documents.Document) documentView {
	return documentView{
		ID:               document.ID.String(),
		OriginalFilename: document.OriginalFilename,
		MIMEType:         document.MIMEType,
		FileExtension:    document.FileExtension,
		FileSizeBytes:    document.FileSizeBytes,
		SHA256:           document.SHA256,
		UploadStatus:     document.UploadStatus,
		ProcessingStatus: document.ProcessingStatus,
		ProcessingError:  newProcessingError(document),
		DeletionStatus:   document.DeletionStatus,
		CompletedAt:      document.CompletedAt,
		CreatedAt:        document.CreatedAt,
		UpdatedAt:        document.UpdatedAt,
	}
}

// failedStatus is the terminal state both the upload and the processing lifecycle record a failure in.
const failedStatus = "failed"

// uploadFailureCategory and processingFailureCategory name the two terminal failure states the safe processing error distinguishes.
const (
	uploadFailureCategory     = "upload"
	processingFailureCategory = "processing"
)

// uploadFailureMessage and processingFailureMessage are the stable, user-facing explanations of the two terminal failure states; neither repeats the internal cause the job row or the summarization run recorded.
const (
	uploadFailureMessage     = "The file upload did not complete."
	processingFailureMessage = "The document could not be processed."
)

// processingErrorView is the bounded, user-safe explanation a failed document carries, derived from the persisted status columns alone so no internal failure text, provider response, storage key or credential can reach the browser.
type processingErrorView struct {
	Category string `json:"category"`
	Message  string `json:"message"`
}

// newProcessingError maps the terminal failure state a stored document carries onto the bounded set of user-safe explanations; a document that reached neither terminal state carries none, so a pending, processing or completed document answers null.
func newProcessingError(document *documents.Document) *processingErrorView {
	switch {
	case document.UploadStatus == failedStatus:
		return &processingErrorView{Category: uploadFailureCategory, Message: uploadFailureMessage}
	case document.ProcessingStatus == failedStatus:
		return &processingErrorView{Category: processingFailureCategory, Message: processingFailureMessage}
	}

	return nil
}
