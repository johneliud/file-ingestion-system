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

const (
	fileField       = "file"
	documentIDParam = "id"
)

const reservedFileSizeBytes int64 = 1

const (
	discardAttempts = 3

	discardDelay = 20 * time.Millisecond
)

var errMultipleParts = errors.New("the request must carry exactly one file part")

const (
	documentNotFoundMessage = "document not found"
	uploadInProgressMessage = "document upload is still in progress"
)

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
	documentRoutes.DELETE("/:id", handlers.requestDeletion)
	documentRoutes.GET("/:id/summary", handlers.readSummary)
	documentRoutes.GET("/:id/summary/download", handlers.downloadSummary)
}

type documentRepository interface {
	Reserve(ctx context.Context, params documents.ReserveParams) (*documents.Document, error)
	CompleteUpload(ctx context.Context, userID, documentID uuid.UUID, fileSizeBytes int64, digest string, complete documents.CompleteUploadFunc) (bool, error)
	MarkFailed(ctx context.Context, userID, documentID uuid.UUID) (bool, error)
	RequestDeletion(ctx context.Context, userID, documentID uuid.UUID) (bool, error)
	GetByID(ctx context.Context, userID, documentID uuid.UUID) (*documents.Document, error)
	ListByUser(ctx context.Context, userID uuid.UUID) ([]*documents.Document, error)
}

type jobQueue interface {
	Enqueue(ctx context.Context, tx pgx.Tx, documentID uuid.UUID) error
}

type documentService struct {
	repository documentRepository
	store      storage.ObjectStorage
	jobs       jobQueue
	inspect    validation.Validator
}

func newDocumentService(repository documentRepository, store storage.ObjectStorage, jobs jobQueue, maxUploadBytes int64) documentService {
	return documentService{
		repository: repository,
		store:      store,
		jobs:       jobs,
		inspect:    validation.New(maxUploadBytes),
	}
}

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

func (s documentService) enqueueProcessing(document *documents.Document) documents.CompleteUploadFunc {
	return func(ctx context.Context, tx pgx.Tx) error {
		return s.jobs.Enqueue(ctx, tx, document.ID)
	}
}

func (s documentService) Get(ctx context.Context, userID, documentID uuid.UUID) (*documents.Document, error) {
	return s.repository.GetByID(ctx, userID, documentID)
}

func (s documentService) List(ctx context.Context, userID uuid.UUID) ([]*documents.Document, error) {
	return s.repository.ListByUser(ctx, userID)
}

func (s documentService) RequestDeletion(ctx context.Context, userID, documentID uuid.UUID) (bool, error) {
	return s.repository.RequestDeletion(ctx, userID, documentID)
}

func (s documentService) stream(ctx context.Context, document *documents.Document, inspection validation.Inspection) (string, int64, error) {
	hashed := validation.NewHashReader(inspection.Content)
	counted := &countingReader{source: hashed}

	if err := s.store.Put(ctx, document.StorageKey, inspection.MediaType, storage.UnknownSize, counted); err != nil {
		return "", 0, err
	}

	return hashed.Sum(), counted.count, nil
}

func (s documentService) abandon(ctx context.Context, document *documents.Document, cause error) error {
	if err := discardObject(ctx, s.store, document.StorageKey); err != nil {
		return errors.Join(cause, fmt.Errorf("delete object of document %s: %w", document.ID, err))
	}
	if _, err := s.repository.MarkFailed(ctx, document.UserID, document.ID); err != nil {
		return errors.Join(cause, fmt.Errorf("mark document %s failed: %w", document.ID, err))
	}

	return cause
}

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

type countingReader struct {
	source io.Reader
	count  int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	read, err := c.source.Read(p)
	c.count += int64(read)

	return read, err
}

type filePart struct {
	filename string
	content  io.Reader
	parts    *multipart.Reader
}

func (f filePart) onlyPart() error {
	if _, err := f.parts.NextPart(); !errors.Is(err, io.EOF) {
		return errMultipleParts
	}

	return nil
}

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

type documentHandlers struct {
	service     documentService
	summaries   summaryService
	eventStream documentEventStream
	logger      *slog.Logger
}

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

func (h documentHandlers) read(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	documentID, err := uuid.Parse(c.Param(documentIDParam))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": documentNotFoundMessage})
		return
	}

	document, err := h.service.Get(c.Request.Context(), userID, documentID)
	if err != nil {
		writeDocumentFailure(c, h.logger, err)
		return
	}

	c.JSON(http.StatusOK, newDocumentView(document))
}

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

func (h documentHandlers) requestDeletion(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	documentID, err := uuid.Parse(c.Param(documentIDParam))
	if err != nil || documentID == uuid.Nil {
		c.JSON(http.StatusNotFound, gin.H{"error": documentNotFoundMessage})
		return
	}

	if _, err := h.service.RequestDeletion(c.Request.Context(), userID, documentID); err != nil {
		writeDocumentFailure(c, h.logger, err)
		return
	}

	c.Status(http.StatusAccepted)
}

func writeDocumentFailure(c *gin.Context, logger *slog.Logger, err error) {
	switch {
	case errors.Is(err, validation.ErrUnsupportedExtension):
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "unsupported file type"})
	case errors.Is(err, errMultipleParts):
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid upload request"})
	case errors.Is(err, storage.ErrObjectTooLarge), errors.Is(err, validation.ErrTooLarge):
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "upload exceeds the size limit"})
	case errors.Is(err, documents.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": documentNotFoundMessage})
	case errors.Is(err, documents.ErrUploadInProgress):
		c.JSON(http.StatusConflict, gin.H{"error": uploadInProgressMessage})
	case errors.Is(err, validation.ErrEmptyContent), errors.Is(err, validation.ErrContentMismatch),
		errors.Is(err, validation.ErrInvalidPDF):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid upload content"})
	default:
		logger.Error("document request failed", "error", loggableError(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
	}
}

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

const failedStatus = "failed"

const (
	uploadFailureCategory     = "upload"
	processingFailureCategory = "processing"
)

const (
	uploadFailureMessage     = "The file upload did not complete."
	processingFailureMessage = "The document could not be processed."
)

type processingErrorView struct {
	Category string `json:"category"`
	Message  string `json:"message"`
}

func newProcessingError(document *documents.Document) *processingErrorView {
	switch {
	case document.UploadStatus == failedStatus:
		return &processingErrorView{Category: uploadFailureCategory, Message: uploadFailureMessage}
	case document.ProcessingStatus == failedStatus:
		return &processingErrorView{Category: processingFailureCategory, Message: processingFailureMessage}
	}

	return nil
}
