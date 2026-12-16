package http

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

// summaryTextExtension is the extension the rendered text is offered under, summaryFallbackName stands in for a display filename that leaves nothing safe behind, and summaryNotFoundMessage answers a refused read without telling a missing document from a missing summary apart.
const (
	summaryTextExtension   = "txt"
	summaryFallbackName    = "summary"
	summaryNotFoundMessage = "summary not found"
)

// summaryRepository is the slice of the summaries repository the read flow needs, so the flow can be exercised without a database.
type summaryRepository interface {
	Read(ctx context.Context, userID, documentID uuid.UUID) (*summaries.Summary, error)
}

// summaryService answers the stored summary of a document its owner may read, and renders the plain text the download offers.
type summaryService struct {
	documents documentService
	summaries summaryRepository
}

// newSummaryService builds the application layer the summary routes delegate to.
func newSummaryService(documents documentService, summaries summaryRepository) summaryService {
	return summaryService{documents: documents, summaries: summaries}
}

// Read returns the current summary of a document that belongs to userID, and summaries.ErrNotFound otherwise.
func (s summaryService) Read(ctx context.Context, userID, documentID uuid.UUID) (*summaries.Summary, error) {
	return s.summaries.Read(ctx, userID, documentID)
}

// Download renders the summary of a document that belongs to userID, together with the safe filename the text is offered under.
func (s summaryService) Download(ctx context.Context, userID, documentID uuid.UUID) (summaryDownload, error) {
	document, err := s.documents.Get(ctx, userID, documentID)
	if err != nil {
		return summaryDownload{}, err
	}

	summary, err := s.summaries.Read(ctx, userID, documentID)
	if err != nil {
		return summaryDownload{}, err
	}

	return summaryDownload{
		Filename: downloadFilename(document),
		Text:     renderSummaryText(summary.Summary),
	}, nil
}

// summaryDownload is the plain text of a stored summary with the safe filename it is offered under.
type summaryDownload struct {
	Filename string
	Text     string
}

// summaryView is the stored summary an owner may read, without the provider or bookkeeping columns a client has no use for.
type summaryView struct {
	DocumentID string             `json:"document_id"`
	Summary    summaryContentView `json:"summary"`
	CreatedAt  time.Time          `json:"created_at"`
	UpdatedAt  time.Time          `json:"updated_at"`
}

// summaryContentView is the validated summary payload, where every field stays present because the stored row is normalized before it is read.
type summaryContentView struct {
	Overview          string   `json:"overview"`
	KeyPoints         []string `json:"key_points"`
	ImportantFindings []string `json:"important_findings"`
	Conclusions       []string `json:"conclusions"`
	NotableDetails    []string `json:"notable_details"`
}

// newSummaryView projects a stored summary row onto the payload its owner may read.
func newSummaryView(summary *summaries.Summary) summaryView {
	return summaryView{
		DocumentID: summary.DocumentID.String(),
		Summary: summaryContentView{
			Overview:          summary.Summary.Overview,
			KeyPoints:         summary.Summary.KeyPoints,
			ImportantFindings: summary.Summary.ImportantFindings,
			Conclusions:       summary.Summary.Conclusions,
			NotableDetails:    summary.Summary.NotableDetails,
		},
		CreatedAt: summary.CreatedAt,
		UpdatedAt: summary.UpdatedAt,
	}
}

// renderSummaryText renders the stored summary with one section per field, so a download is deterministic and a field that holds no entry still carries its heading.
func renderSummaryText(summary summaries.StructuredSummary) string {
	sections := []struct {
		heading  string
		entries  []string
		bulleted bool
	}{
		{heading: "Overview", entries: []string{summary.Overview}},
		{heading: "Key points", entries: summary.KeyPoints, bulleted: true},
		{heading: "Important findings", entries: summary.ImportantFindings, bulleted: true},
		{heading: "Conclusions", entries: summary.Conclusions, bulleted: true},
		{heading: "Notable details", entries: summary.NotableDetails, bulleted: true},
	}

	var text strings.Builder
	for _, section := range sections {
		text.WriteString(section.heading)
		text.WriteString("\n\n")
		for _, entry := range section.entries {
			if section.bulleted {
				text.WriteString("- ")
			}
			text.WriteString(entry)
			text.WriteString("\n")
		}
		text.WriteString("\n")
	}

	return text.String()
}

// downloadFilename derives the .txt filename the text is offered under from the display filename the document was stored with.
func downloadFilename(document *documents.Document) string {
	return headerSafeFilename(displayBaseName(document)) + "." + summaryTextExtension
}

// displayBaseName strips the extension the stored row carries, so the derived name does not repeat it.
func displayBaseName(document *documents.Document) string {
	extension := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(document.FileExtension), "."))
	if extension == "" {
		return document.OriginalFilename
	}

	suffix := "." + extension
	if strings.HasSuffix(strings.ToLower(document.OriginalFilename), suffix) {
		return document.OriginalFilename[:len(document.OriginalFilename)-len(suffix)]
	}

	return document.OriginalFilename
}

// headerSafeFilename keeps only the characters a quoted header value can carry as they are, so a stored display filename never reaches the response header unescaped.
func headerSafeFilename(name string) string {
	var safe strings.Builder
	for _, character := range name {
		switch {
		case character >= 'a' && character <= 'z',
			character >= 'A' && character <= 'Z',
			character >= '0' && character <= '9',
			character == '-', character == '_', character == '.':
			safe.WriteRune(character)
		case character == ' ':
			safe.WriteRune('_')
		}
	}
	if strings.Trim(safe.String(), ".") == "" {
		return summaryFallbackName
	}

	return safe.String()
}

// readSummary answers the stored summary of the owner's own document.
func (h documentHandlers) readSummary(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	documentID, err := uuid.Parse(c.Param(documentIDParam))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": summaryNotFoundMessage})
		return
	}

	summary, err := h.summaries.Read(c.Request.Context(), userID, documentID)
	if err != nil {
		writeSummaryFailure(c, h.logger, err)
		return
	}

	c.JSON(http.StatusOK, newSummaryView(summary))
}

// downloadSummary answers the owner's own summary as a plain-text attachment.
func (h documentHandlers) downloadSummary(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	documentID, err := uuid.Parse(c.Param(documentIDParam))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": summaryNotFoundMessage})
		return
	}

	download, err := h.summaries.Download(c.Request.Context(), userID, documentID)
	if err != nil {
		writeSummaryFailure(c, h.logger, err)
		return
	}

	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", download.Filename))
	c.Header("Cache-Control", "private, no-store")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(download.Text))
}

// writeSummaryFailure answers a summary failure with its documented status code and no internal detail, and keeps any other failure an operator has to see in the log line.
func writeSummaryFailure(c *gin.Context, logger *slog.Logger, err error) {
	switch {
	case errors.Is(err, summaries.ErrNotFound), errors.Is(err, summaries.ErrDocumentNotFound),
		errors.Is(err, documents.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": summaryNotFoundMessage})
	default:
		logger.Error("summary request failed", "error", loggableError(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
	}
}
