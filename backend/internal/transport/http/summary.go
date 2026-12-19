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

const (
	summaryTextExtension   = "txt"
	summaryFallbackName    = "summary"
	summaryNotFoundMessage = "summary not found"
)

type summaryRepository interface {
	Read(ctx context.Context, userID, documentID uuid.UUID) (*summaries.Summary, error)
}

type summaryService struct {
	documents documentService
	summaries summaryRepository
}

func newSummaryService(documents documentService, summaries summaryRepository) summaryService {
	return summaryService{documents: documents, summaries: summaries}
}

func (s summaryService) Read(ctx context.Context, userID, documentID uuid.UUID) (*summaries.Summary, error) {
	return s.summaries.Read(ctx, userID, documentID)
}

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

type summaryDownload struct {
	Filename string
	Text     string
}

type summaryView struct {
	DocumentID string             `json:"document_id"`
	Summary    summaryContentView `json:"summary"`
	CreatedAt  time.Time          `json:"created_at"`
	UpdatedAt  time.Time          `json:"updated_at"`
}

type summaryContentView struct {
	Overview          string   `json:"overview"`
	KeyPoints         []string `json:"key_points"`
	ImportantFindings []string `json:"important_findings"`
	Conclusions       []string `json:"conclusions"`
	NotableDetails    []string `json:"notable_details"`
}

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

func downloadFilename(document *documents.Document) string {
	return headerSafeFilename(displayBaseName(document)) + "." + summaryTextExtension
}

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
