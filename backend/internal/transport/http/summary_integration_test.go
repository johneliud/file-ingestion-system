package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summaries"
)

// These tests follow the TEST_DATABASE_URL and STORAGE_* conventions: they run only when both are exported, and skip with a clear message when they are not. The summary rows are written through the repository the API serves, so the read path is exercised against a row Save would have stored.

func TestSummaryEndpointAnswersTheOwner(t *testing.T) {
	engine, pool, store := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	documentID := uploadSummaryDocument(t, engine, pool, store, cookie, token, "report.pdf")
	owner := mustParseUUID(t, documentRowByID(t, pool, documentID).userID)
	seedStoredSummary(t, pool, owner, documentID)

	recorder := serveDocumentSummary(t, engine, cookie, documentID.String(), summaryPath)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	var answer summaryView
	decodeRegistrationResponse(t, strings.NewReader(recorder.Body.String()), &answer)
	if answer.DocumentID != documentID.String() {
		t.Errorf("document id = %q, want %q", answer.DocumentID, documentID.String())
	}
	if answer.Summary.Overview != "The document reports revenue for two quarters." {
		t.Errorf("overview = %q, want the stored one", answer.Summary.Overview)
	}
	if answer.CreatedAt.IsZero() || answer.UpdatedAt.IsZero() {
		t.Errorf("timestamps = (%v, %v), want both set", answer.CreatedAt, answer.UpdatedAt)
	}

	body := recorder.Body.String()
	var envelope map[string]json.RawMessage
	decodeRegistrationResponse(t, strings.NewReader(body), &envelope)
	if len(envelope) != 4 {
		t.Errorf("fields = %v, want the four documented ones", envelope)
	}
	var summaryFields map[string]json.RawMessage
	decodeRegistrationResponse(t, strings.NewReader(string(envelope["summary"])), &summaryFields)
	if len(summaryFields) != 5 {
		t.Errorf("summary fields = %v, want the five documented ones", summaryFields)
	}
	// The provider, model and token columns of the stored row never reach the client.
	for _, secret := range []string{"provider", "model", "token", "openrouter", "users/"} {
		if strings.Contains(body, secret) {
			t.Errorf("body = %s, must not carry %q", body, secret)
		}
	}
}

func TestSummaryEndpointKeepsEmptyArraysPresent(t *testing.T) {
	engine, pool, store := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	documentID := uploadSummaryDocument(t, engine, pool, store, cookie, token, "sparse.pdf")
	seedStoredSummaryFields(t, pool, mustParseUUID(t, documentRowByID(t, pool, documentID).userID), documentID,
		summaries.StructuredSummary{
			Overview:          "The document reports revenue for two quarters.",
			KeyPoints:         []string{},
			ImportantFindings: []string{},
			Conclusions:       []string{},
			NotableDetails:    []string{},
		})

	recorder := serveDocumentSummary(t, engine, cookie, documentID.String(), summaryPath)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	body := recorder.Body.String()
	for _, field := range []string{"key_points", "important_findings", "conclusions", "notable_details"} {
		if !strings.Contains(body, `"`+field+`":[]`) {
			t.Errorf("body = %s, want %q carried as an empty array", body, field)
		}
	}

	download := serveDocumentSummary(t, engine, cookie, documentID.String(), summaryDownloadPath)
	if download.Code != http.StatusOK {
		t.Fatalf("download status = %d, want %d, body = %s", download.Code, http.StatusOK, download.Body.String())
	}
	// Every field keeps its heading in the text, and the arrays without an entry carry none.
	for _, heading := range []string{"Overview", "Key points", "Important findings", "Conclusions", "Notable details"} {
		if !strings.Contains(download.Body.String(), heading+"\n\n") {
			t.Errorf("text = %q, want the %q heading", download.Body.String(), heading)
		}
	}
}

func TestSummaryEndpointReportsAMissingSummary(t *testing.T) {
	engine, pool, store := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	documentID := uploadSummaryDocument(t, engine, pool, store, cookie, token, "pending.pdf")

	recorder := serveDocumentSummary(t, engine, cookie, documentID.String(), summaryPath)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusNotFound, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"summary not found"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestSummaryEndpointHidesAnotherUsersSummary(t *testing.T) {
	engine, pool, store := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	documentID := uploadSummaryDocument(t, engine, pool, store, cookie, token, "private.pdf")
	seedStoredSummary(t, pool, mustParseUUID(t, documentRowByID(t, pool, documentID).userID), documentID)

	otherCookie, _ := documentTestSession(t, engine)
	for _, path := range []string{summaryPath, summaryDownloadPath} {
		recorder := serveDocumentSummary(t, engine, otherCookie, documentID.String(), path)

		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d for %s, want %d, body = %s", recorder.Code, path, http.StatusNotFound, recorder.Body.String())
		}
		if got, want := recorder.Body.String(), `{"error":"summary not found"}`; got != want {
			t.Errorf("body = %s, want %s", got, want)
		}
	}

	unknown := serveDocumentSummary(t, engine, cookie, uuid.NewString(), summaryPath)
	if unknown.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d for an unknown document, body = %s",
			unknown.Code, http.StatusNotFound, unknown.Body.String())
	}
}

func TestSummaryDownloadEndpointAnswersTheTextAttachment(t *testing.T) {
	engine, pool, store := newDocumentTestEngine(t, nil)

	cookie, token := documentTestSession(t, engine)
	// The upload flow reduces the client filename to display metadata, so the derived download name carries neither the path nor the characters a header cannot hold.
	documentID := uploadSummaryDocument(t, engine, pool, store, cookie, token, `../../etc/password report.pdf`)
	seedStoredSummary(t, pool, mustParseUUID(t, documentRowByID(t, pool, documentID).userID), documentID)

	recorder := serveDocumentSummary(t, engine, cookie, documentID.String(), summaryDownloadPath)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	if got, want := recorder.Header().Get("Content-Type"), "text/plain; charset=utf-8"; got != want {
		t.Errorf("content type = %q, want %q", got, want)
	}
	disposition := recorder.Header().Get("Content-Disposition")
	if disposition != `attachment; filename="password_report.txt"` {
		t.Errorf("content disposition = %q, want the safe derived name", disposition)
	}
	for _, unsafe := range []string{"../", "/", "\\", "\n", "\r"} {
		if strings.Contains(disposition, unsafe) {
			t.Errorf("content disposition = %q, must not carry %q", disposition, unsafe)
		}
	}
	if got, want := recorder.Header().Get("Cache-Control"), "private, no-store"; got != want {
		t.Errorf("cache control = %q, want %q", got, want)
	}

	body := recorder.Body.String()
	if !strings.HasPrefix(body, "Overview\n\n") || !strings.Contains(body, "- Quarter one revenue\n") {
		t.Errorf("text = %q, want the rendered stored summary", body)
	}
	for _, heading := range []string{"Key points", "Important findings", "Conclusions", "Notable details"} {
		if !strings.Contains(body, heading+"\n\n") {
			t.Errorf("text = %q, want the %q heading", body, heading)
		}
	}
}

func TestSummaryEndpointsRequireAuthenticationAndTheAPIVersion(t *testing.T) {
	t.Run("an unauthenticated read", func(t *testing.T) {
		engine, _, _ := newDocumentTestEngine(t, nil)

		recorder := serveDocumentSummary(t, engine, nil, uuid.NewString(), summaryPath)

		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnauthorized, recorder.Body.String())
		}
		if got, want := recorder.Body.String(), `{"error":"authentication required"}`; got != want {
			t.Errorf("body = %s, want %s", got, want)
		}
	})

	t.Run("an unversioned read", func(t *testing.T) {
		engine, _, _ := newDocumentTestEngine(t, nil)

		cookie, _ := documentTestSession(t, engine)
		request := documentSummaryRequest(t, cookie, uuid.NewString(), summaryPath)
		request.Header.Del(apiVersionHeader)
		recorder := serveRequest(engine, request)

		if recorder.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
		}
	})
}

// uploadSummaryDocument stores one document through the upload endpoint and returns its id.
func uploadSummaryDocument(t *testing.T, engine *gin.Engine, pool *pgxpool.Pool, store storage.ObjectStorage, cookie *http.Cookie, token, filename string) uuid.UUID {
	t.Helper()

	recorder := serveDocumentUpload(t, engine, cookie, token, filename, pdfUpload())
	if recorder.Code != http.StatusCreated {
		t.Fatalf("upload status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	var created documentView
	decodeRegistrationResponse(t, recorder.Body, &created)
	documentID := mustParseUUID(t, created.ID)
	cleanupDocumentObject(t, store, documentRowByID(t, pool, documentID).storageKey)

	return documentID
}

// seedStoredSummary stores a summary with one entry in every array for a document, through the repository the API serves.
func seedStoredSummary(t *testing.T, pool *pgxpool.Pool, userID, documentID uuid.UUID) {
	t.Helper()

	seedStoredSummaryFields(t, pool, userID, documentID, summaries.StructuredSummary{
		Overview:          "The document reports revenue for two quarters.",
		KeyPoints:         []string{"Quarter one revenue"},
		ImportantFindings: []string{"Quarter two revenue"},
		Conclusions:       []string{"Revenue is recorded per quarter."},
		NotableDetails:    []string{"Two pages of revenue figures."},
	})
}

// seedStoredSummaryFields stores one summary payload for a document through the repository the API serves, so the read path answers a row Save would have written.
func seedStoredSummaryFields(t *testing.T, pool *pgxpool.Pool, userID, documentID uuid.UUID, summary summaries.StructuredSummary) {
	t.Helper()

	repository, err := summaries.NewRepository(pool)
	if err != nil {
		t.Fatalf("summaries.NewRepository() error = %v", err)
	}

	inputTokens, outputTokens, totalTokens := int32(100), int32(25), int32(125)
	params := summaries.SaveParams{
		Summary:              summary,
		Provider:             "openrouter",
		Model:                "test-model",
		InputTokens:          &inputTokens,
		OutputTokens:         &outputTokens,
		TotalTokens:          &totalTokens,
		GenerationDurationMs: 1500,
		Status:               summaries.StatusCompleted,
	}
	if err := repository.Save(context.Background(), userID, documentID, params); err != nil {
		t.Fatalf("Save() summary error = %v", err)
	}
}

// documentSummaryRequest builds a request for one summary route carrying the session and the API version.
func documentSummaryRequest(t *testing.T, cookie *http.Cookie, documentID, path string) *http.Request {
	t.Helper()

	request := httptest.NewRequest(http.MethodGet, "/documents/"+documentID+path, nil)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	request.Header.Set(apiVersionHeader, supportedAPIVersion)

	return request
}

// serveDocumentSummary serves one summary route for the session that asked for it.
func serveDocumentSummary(t *testing.T, engine *gin.Engine, cookie *http.Cookie, documentID, path string) *httptest.ResponseRecorder {
	t.Helper()

	return serveRequest(engine, documentSummaryRequest(t, cookie, documentID, path))
}
