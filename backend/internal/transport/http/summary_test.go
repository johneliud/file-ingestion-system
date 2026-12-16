package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

// summaryPath and summaryDownloadPath are the routes mounted under one document, named so a route reads as the resource it serves.
const (
	summaryPath         = "/summary"
	summaryDownloadPath = "/summary/download"
)

// storedSummary is the summary the read routes answer with, carrying one entry in every array.
var storedSummary = summaries.Summary{
	DocumentID: uuid.New(),
	Summary: summaries.StructuredSummary{
		Overview:          "The document reports revenue for two quarters.",
		KeyPoints:         []string{"Quarter one revenue"},
		ImportantFindings: []string{"Quarter two revenue"},
		Conclusions:       []string{"Revenue is recorded per quarter."},
		NotableDetails:    []string{"Two pages of revenue figures."},
	},
	Provider:             "openrouter",
	Model:                "test-model",
	GenerationDurationMs: 1500,
	Status:               summaries.StatusCompleted,
	CreatedAt:            time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
	UpdatedAt:            time.Date(2026, time.January, 2, 3, 4, 6, 0, time.UTC),
}

func TestReadSummaryAnswersTheOwner(t *testing.T) {
	engine, _, summaryRows := newSummaryTestEngine(t)
	seedSummaryRow(t, summaryRows, uploadTestUser, storedSummary)

	recorder := serveSummaryRequest(t, engine, uploadTestUser.String(), storedSummary.DocumentID.String(), summaryPath)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	var answer summaryView
	decodeRegistrationResponse(t, strings.NewReader(recorder.Body.String()), &answer)
	if answer.DocumentID != storedSummary.DocumentID.String() {
		t.Errorf("document id = %q, want %q", answer.DocumentID, storedSummary.DocumentID.String())
	}
	if answer.Summary.Overview != storedSummary.Summary.Overview {
		t.Errorf("overview = %q, want %q", answer.Summary.Overview, storedSummary.Summary.Overview)
	}
	if !answer.CreatedAt.Equal(storedSummary.CreatedAt) || !answer.UpdatedAt.Equal(storedSummary.UpdatedAt) {
		t.Errorf("timestamps = (%v, %v), want (%v, %v)",
			answer.CreatedAt, answer.UpdatedAt, storedSummary.CreatedAt, storedSummary.UpdatedAt)
	}

	// The answer carries exactly the documented fields, so the provider, model and token columns never reach the client.
	body := recorder.Body.String()
	var envelope map[string]json.RawMessage
	decodeRegistrationResponse(t, strings.NewReader(body), &envelope)
	wantFields := []string{"document_id", "summary", "created_at", "updated_at"}
	if len(envelope) != len(wantFields) {
		t.Errorf("fields = %v, want %v", envelope, wantFields)
	}
	var summaryFields map[string]json.RawMessage
	decodeRegistrationResponse(t, bytes.NewReader(envelope["summary"]), &summaryFields)
	wantSummaryFields := []string{"overview", "key_points", "important_findings", "conclusions", "notable_details"}
	if len(summaryFields) != len(wantSummaryFields) {
		t.Errorf("summary fields = %v, want %v", summaryFields, wantSummaryFields)
	}
	for _, secret := range []string{"provider", "model", "token", "openrouter", "users/"} {
		if strings.Contains(body, secret) {
			t.Errorf("body = %s, must not carry %q", body, secret)
		}
	}
}

func TestReadSummaryKeepsEmptyArraysPresent(t *testing.T) {
	engine, _, summaryRows := newSummaryTestEngine(t)
	summary := storedSummary
	summary.Summary.KeyPoints = []string{}
	summary.Summary.ImportantFindings = []string{}
	summary.Summary.Conclusions = []string{}
	summary.Summary.NotableDetails = []string{}
	seedSummaryRow(t, summaryRows, uploadTestUser, summary)

	recorder := serveSummaryRequest(t, engine, uploadTestUser.String(), summary.DocumentID.String(), summaryPath)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	body := recorder.Body.String()
	for _, field := range []string{"key_points", "important_findings", "conclusions", "notable_details"} {
		if !strings.Contains(body, `"`+field+`":[]`) {
			t.Errorf("body = %s, want %q carried as an empty array", body, field)
		}
	}
}

func TestReadSummaryAnswersAMissingSummaryLikeAMissingDocument(t *testing.T) {
	tests := []struct {
		name       string
		userID     string
		documentID string
	}{
		{name: "a document without a summary", userID: uploadTestUser.String(), documentID: storedSummary.DocumentID.String()},
		{name: "another user's document", userID: uuid.NewString(), documentID: storedSummary.DocumentID.String()},
		{name: "an unknown document", userID: uploadTestUser.String(), documentID: uuid.NewString()},
		{name: "an id that is not a uuid", userID: uploadTestUser.String(), documentID: "not-a-uuid"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, _, summaryRows := newSummaryTestEngine(t)
			// The stored summary belongs to another document, so the one asked for has none.
			other := storedSummary
			other.DocumentID = uuid.New()
			seedSummaryRow(t, summaryRows, uploadTestUser, other)

			recorder := serveSummaryRequest(t, engine, test.userID, test.documentID, summaryPath)

			if recorder.Code != http.StatusNotFound {
				t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusNotFound, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"summary not found"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		})
	}
}

func TestReadSummaryHidesAnInternalFailure(t *testing.T) {
	engine, _, summaryRows := newSummaryTestEngine(t)
	seedSummaryRow(t, summaryRows, uploadTestUser, storedSummary)
	summaryRows.readError = errors.New("the summary store is unavailable")

	recorder := serveSummaryRequest(t, engine, uploadTestUser.String(), storedSummary.DocumentID.String(), summaryPath)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"internal server error"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	if body := recorder.Body.String(); strings.Contains(body, "unavailable") {
		t.Errorf("body = %s, must not carry the storage failure", body)
	}
}

func TestDownloadSummaryRendersTheTextAndItsHeaders(t *testing.T) {
	engine, _, summaryRows := newSummaryTestEngine(t)
	documentID := seedDocumentUpload(t, engine, "report.pdf")
	summary := storedSummary
	summary.DocumentID = documentID
	summary.Summary.ImportantFindings = []string{}
	seedSummaryRow(t, summaryRows, uploadTestUser, summary)

	recorder := serveSummaryRequest(t, engine, uploadTestUser.String(), documentID.String(), summaryDownloadPath)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	if got, want := recorder.Header().Get("Content-Type"), "text/plain; charset=utf-8"; got != want {
		t.Errorf("content type = %q, want %q", got, want)
	}
	if got, want := recorder.Header().Get("Content-Disposition"), `attachment; filename="report.txt"`; got != want {
		t.Errorf("content disposition = %q, want %q", got, want)
	}
	if got, want := recorder.Header().Get("Cache-Control"), "private, no-store"; got != want {
		t.Errorf("cache control = %q, want %q", got, want)
	}

	// Every field carries its heading, and the field whose array holds no entry still carries it.
	want := `Overview

The document reports revenue for two quarters.

Key points

- Quarter one revenue

Important findings


Conclusions

- Revenue is recorded per quarter.

Notable details

- Two pages of revenue figures.

`
	if got := recorder.Body.String(); got != want {
		t.Errorf("body = %q, want %q", got, want)
	}

	// The rendering is deterministic, so the same summary always answers the same bytes.
	again := serveSummaryRequest(t, engine, uploadTestUser.String(), documentID.String(), summaryDownloadPath)
	if again.Body.String() != recorder.Body.String() {
		t.Errorf("second body = %q, want the first %q", again.Body.String(), recorder.Body.String())
	}
}

func TestDownloadSummaryDerivesASafeFilename(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		want     string
	}{
		{name: "a plain name", filename: "report.pdf", want: `attachment; filename="report.txt"`},
		{name: "a path a client sent", filename: "../../etc/passwd.pdf", want: `attachment; filename="passwd.txt"`},
		{name: "quotes and a semicolon", filename: `quote"and;semicolon report.pdf`, want: `attachment; filename="quoteandsemicolon_report.txt"`},
		{name: "characters outside ASCII", filename: "résumé.pdf", want: `attachment; filename="rsum.txt"`},
		{name: "a name that is only separators and dots", filename: "...pdf", want: `attachment; filename="summary.txt"`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, _, summaryRows := newSummaryTestEngine(t)
			documentID := seedDocumentUpload(t, engine, test.filename)
			summary := storedSummary
			summary.DocumentID = documentID
			seedSummaryRow(t, summaryRows, uploadTestUser, summary)

			recorder := serveSummaryRequest(t, engine, uploadTestUser.String(), documentID.String(), summaryDownloadPath)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
			}

			disposition := recorder.Header().Get("Content-Disposition")
			if disposition != test.want {
				t.Errorf("content disposition = %q, want %q", disposition, test.want)
			}
			for _, unsafe := range []string{"../", "/", "\\", "\n", "\r", "résumé", ".."} {
				if strings.Contains(disposition, unsafe) {
					t.Errorf("content disposition = %q, must not carry %q", disposition, unsafe)
				}
			}
		})
	}
}

func TestDownloadSummaryAnswersAMissingSummaryLikeAMissingDocument(t *testing.T) {
	tests := []struct {
		name       string
		userID     string
		documentID string
	}{
		{name: "a document without a summary", userID: uploadTestUser.String(), documentID: storedSummary.DocumentID.String()},
		{name: "another user's document", userID: uuid.NewString(), documentID: storedSummary.DocumentID.String()},
		{name: "an unknown document", userID: uploadTestUser.String(), documentID: uuid.NewString()},
		{name: "an id that is not a uuid", userID: uploadTestUser.String(), documentID: "not-a-uuid"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, _, summaryRows := newSummaryTestEngine(t)
			// The stored summary belongs to another document, so the one asked for has none.
			other := storedSummary
			other.DocumentID = uuid.New()
			seedSummaryRow(t, summaryRows, uploadTestUser, other)

			recorder := serveSummaryRequest(t, engine, test.userID, test.documentID, summaryDownloadPath)

			if recorder.Code != http.StatusNotFound {
				t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusNotFound, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"summary not found"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
			if disposition := recorder.Header().Get("Content-Disposition"); disposition != "" {
				t.Errorf("content disposition = %q, want none for a refused download", disposition)
			}
		})
	}
}

// newSummaryTestEngine serves the document and summary routes over the collaborators a case supplies.
func newSummaryTestEngine(t *testing.T) (*gin.Engine, *fakeRepository, *fakeSummaryRepository) {
	t.Helper()

	engine, repository, _, summaryRows := newUploadTestEngineOver(t, newFakeStore(unitMaxUploadBytes))

	return engine, repository, summaryRows
}

// seedDocumentUpload stores one document for the seeded identity through the upload route and returns its id, so the summary routes answer the row the route really wrote.
func seedDocumentUpload(t *testing.T, engine *gin.Engine, filename string) uuid.UUID {
	t.Helper()

	uploaded := serveUpload(t, engine, uploadRequest(t, filename, pdfUpload()))
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload status = %d, want %d, body = %s", uploaded.Code, http.StatusCreated, uploaded.Body.String())
	}

	var created documentView
	decodeRegistrationResponse(t, uploaded.Body, &created)
	documentID, err := uuid.Parse(created.ID)
	if err != nil {
		t.Fatalf("id = %q, want a server-generated uuid", created.ID)
	}

	return documentID
}

// serveSummaryRequest reads one summary route for the identity the header names, which is how a cross-user read is served.
func serveSummaryRequest(t *testing.T, engine *gin.Engine, userID, documentID, route string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/documents/"+documentID+route, nil)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set("X-Test-User", userID)
	engine.ServeHTTP(recorder, request)

	return recorder
}

// seedSummaryRow stores one summary row the read routes answer with.
func seedSummaryRow(t *testing.T, summaryRows *fakeSummaryRepository, userID uuid.UUID, summary summaries.Summary) {
	t.Helper()

	summaryRows.rows[summary.DocumentID] = fakeSummaryRow{userID: userID, summary: summary}
}

// fakeSummaryRepository is an in-memory summaryRepository that answers the reads a case seeded and can be made to fail.
type fakeSummaryRepository struct {
	rows      map[uuid.UUID]fakeSummaryRow
	readError error
}

// fakeSummaryRow is one stored summary with the owner it belongs to.
type fakeSummaryRow struct {
	userID  uuid.UUID
	summary summaries.Summary
}

func newFakeSummaryRepository() *fakeSummaryRepository {
	return &fakeSummaryRepository{rows: make(map[uuid.UUID]fakeSummaryRow)}
}

func (f *fakeSummaryRepository) Read(_ context.Context, userID, documentID uuid.UUID) (*summaries.Summary, error) {
	if f.readError != nil {
		return nil, f.readError
	}

	row, ok := f.rows[documentID]
	if !ok || row.userID != userID {
		return nil, fmt.Errorf("read summary of document %s for user %s: %w", documentID, userID, summaries.ErrNotFound)
	}

	stored := row.summary

	return &stored, nil
}
