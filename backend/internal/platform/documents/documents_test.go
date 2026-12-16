package documents

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/johneliud/file-ingestion-system/backend/internal/validation"
)

const (
	// integrationMigrationsDir is the repository migrations directory, relative to this package.
	integrationMigrationsDir = "../../../migrations"

	// storedDigest is a stand-in for the SHA-256 digest of a stored object.
	storedDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestReserveReportsAnUploadingDocument(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "reserve@example.com")

	document, err := repository.Reserve(context.Background(), ReserveParams{
		UserID:           userID,
		OriginalFilename: "quarterly-report.pdf",
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    2048,
		SHA256:           storedDigest,
	})
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}

	if document.ID == uuid.Nil {
		t.Error("Reserve() id is the nil uuid, want a server-generated one")
	}
	wantKey := "users/" + userID.String() + "/" + document.ID.String()
	if document.StorageKey != wantKey {
		t.Errorf("Reserve() storage key = %q, want %q", document.StorageKey, wantKey)
	}
	if document.UploadStatus != "uploading" {
		t.Errorf("Reserve() upload status = %q, want uploading", document.UploadStatus)
	}
	if document.ProcessingStatus != "pending" || document.DeletionStatus != "active" {
		t.Errorf("Reserve() lifecycles = (%q, %q), want (pending, active)", document.ProcessingStatus, document.DeletionStatus)
	}
	if document.OriginalFilename != "quarterly-report.pdf" {
		t.Errorf("Reserve() original filename = %q, want the name it was given", document.OriginalFilename)
	}
	if document.MIMEType != "application/pdf" || document.FileExtension != "pdf" || document.FileSizeBytes != 2048 {
		t.Errorf("Reserve() metadata = (%q, %q, %d), want the values it was given", document.MIMEType, document.FileExtension, document.FileSizeBytes)
	}
	if document.SHA256 != "" {
		t.Errorf("Reserve() sha256 = %q, want it empty until the stored object is measured", document.SHA256)
	}
	if document.CompletedAt != nil {
		t.Errorf("Reserve() completed_at = %v, want NULL", document.CompletedAt)
	}
	if document.CreatedAt.IsZero() || document.UpdatedAt.IsZero() {
		t.Errorf("Reserve() timestamps = (%v, %v), want both set", document.CreatedAt, document.UpdatedAt)
	}

	read, err := repository.GetByID(context.Background(), userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after Reserve() error = %v", err)
	}
	if read.StorageKey != wantKey {
		t.Errorf("GetByID() storage key = %q, want %q (the in-flight upload must be discoverable)", read.StorageKey, wantKey)
	}

	upload, processing, deletion := documentStatuses(t, pool, document.ID)
	if upload != "uploading" || processing != "pending" || deletion != "active" {
		t.Errorf("stored lifecycles = (%q, %q, %q), want (uploading, pending, active)", upload, processing, deletion)
	}
}

func TestReserveGivesEveryUploadItsOwnKey(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "distinct@example.com")
	ctx := context.Background()

	params := ReserveParams{
		UserID:           userID,
		OriginalFilename: "duplicate.pdf",
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    1024,
	}

	first, err := repository.Reserve(ctx, params)
	if err != nil {
		t.Fatalf("Reserve() first error = %v", err)
	}
	second, err := repository.Reserve(ctx, params)
	if err != nil {
		t.Fatalf("Reserve() second error = %v", err)
	}

	if first.ID == second.ID || first.StorageKey == second.StorageKey {
		t.Errorf("Reserve() ids = (%s, %s) and keys = (%q, %q), want a distinct pair per upload",
			first.ID, second.ID, first.StorageKey, second.StorageKey)
	}
	if rows := countDocuments(t, pool); rows != 2 {
		t.Errorf("document rows = %d, want 2", rows)
	}
}

func TestReserveRejectsValuesTheColumnsCannotHold(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "reject@example.com")
	ctx := context.Background()

	cases := []struct {
		name   string
		params ReserveParams
	}{
		{
			name:   "no owner",
			params: ReserveParams{OriginalFilename: "orphan.pdf", MIMEType: "application/pdf", FileExtension: "pdf", FileSizeBytes: 1},
		},
		{
			name:   "no filename",
			params: ReserveParams{UserID: userID, MIMEType: "application/pdf", FileExtension: "pdf", FileSizeBytes: 1},
		},
		{
			name:   "no size",
			params: ReserveParams{UserID: userID, OriginalFilename: "empty.pdf", MIMEType: "application/pdf", FileExtension: "pdf"},
		},
		{
			name: "filename past the column limit",
			params: ReserveParams{
				UserID:           userID,
				OriginalFilename: strings.Repeat("a", validation.MaxFilenameLength+1) + ".pdf",
				MIMEType:         "application/pdf",
				FileExtension:    "pdf",
				FileSizeBytes:    1,
			},
		},
		{
			name:   "no mime type",
			params: ReserveParams{UserID: userID, OriginalFilename: "typed.pdf", FileExtension: "pdf", FileSizeBytes: 1},
		},
		{
			name: "mime type past the column limit",
			params: ReserveParams{
				UserID:           userID,
				OriginalFilename: "typed.pdf",
				MIMEType:         strings.Repeat("a", 128),
				FileExtension:    "pdf",
				FileSizeBytes:    1,
			},
		},
		{
			name:   "no file extension",
			params: ReserveParams{UserID: userID, OriginalFilename: "ext.pdf", MIMEType: "application/pdf", FileSizeBytes: 1},
		},
		{
			name: "file extension past the column limit",
			params: ReserveParams{
				UserID:           userID,
				OriginalFilename: "ext.pdf",
				MIMEType:         "application/pdf",
				FileExtension:    strings.Repeat("a", 11),
				FileSizeBytes:    1,
			},
		},
	}
	for _, testCase := range cases {
		if _, err := repository.Reserve(ctx, testCase.params); err == nil {
			t.Errorf("Reserve() with %s error = nil, want a rejection", testCase.name)
		}
	}
	if rows := countDocuments(t, pool); rows != 0 {
		t.Errorf("document rows = %d, want 0 after rejected reservations", rows)
	}
}

func TestReserveStoresAFilenameWithSQLMetacharactersVerbatim(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "metacharacters@example.com")
	ctx := context.Background()

	filename := `quarterly "report" 100%; DROP TABLE documents; --.pdf`
	document, err := repository.Reserve(ctx, ReserveParams{
		UserID:           userID,
		OriginalFilename: filename,
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    512,
	})
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}

	read, err := repository.GetByID(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if read.OriginalFilename != filename {
		t.Errorf("GetByID() original filename = %q, want %q read back verbatim", read.OriginalFilename, filename)
	}
	if rows := countDocuments(t, pool); rows != 1 {
		t.Errorf("document rows = %d, want 1 (no statement was executed from the filename)", rows)
	}
}

func TestMarkUploadedAppliesOnce(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "uploaded@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "uploaded.pdf")

	first, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest)
	if err != nil {
		t.Fatalf("MarkUploaded() first error = %v", err)
	}
	if !first {
		t.Error("MarkUploaded() first = false, want the guard to accept the transition")
	}

	second, err := repository.MarkUploaded(ctx, userID, document.ID, 4096, storedDigest)
	if err != nil {
		t.Fatalf("MarkUploaded() second error = %v", err)
	}
	if second {
		t.Error("MarkUploaded() second = true, want the repeated attempt to be a no-op")
	}

	read, err := repository.GetByID(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if read.UploadStatus != "uploaded" {
		t.Errorf("upload status = %q, want uploaded", read.UploadStatus)
	}
	if read.FileSizeBytes != 2048 || read.SHA256 != storedDigest {
		t.Errorf("stored object metadata = (%d, %q), want the values of the first transition", read.FileSizeBytes, read.SHA256)
	}
}

func TestMarkFailedAppliesOnce(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "failed@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "failed.pdf")

	first, err := repository.MarkFailed(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("MarkFailed() first error = %v", err)
	}
	if !first {
		t.Error("MarkFailed() first = false, want the guard to accept the transition")
	}

	second, err := repository.MarkFailed(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("MarkFailed() second error = %v", err)
	}
	if second {
		t.Error("MarkFailed() second = true, want the repeated attempt to be a no-op")
	}

	if upload, _, _ := documentStatuses(t, pool, document.ID); upload != "failed" {
		t.Errorf("upload status = %q, want failed", upload)
	}
}

func TestTerminalUploadStatesAreNotReentered(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "terminal@example.com")
	ctx := context.Background()

	uploaded := reserveTestDocument(t, repository, userID, "already-uploaded.pdf")
	failed := reserveTestDocument(t, repository, userID, "already-failed.pdf")

	if _, err := repository.MarkUploaded(ctx, userID, uploaded.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkFailed(ctx, userID, failed.ID); err != nil {
		t.Fatalf("MarkFailed() error = %v", err)
	}

	if applied, err := repository.MarkFailed(ctx, userID, uploaded.ID); err != nil || applied {
		t.Errorf("MarkFailed() on an uploaded document = (%v, %v), want (false, no error)", applied, err)
	}
	if applied, err := repository.MarkUploaded(ctx, userID, failed.ID, 2048, storedDigest); err != nil || applied {
		t.Errorf("MarkUploaded() on a failed document = (%v, %v), want (false, no error)", applied, err)
	}

	if upload, _, _ := documentStatuses(t, pool, uploaded.ID); upload != "uploaded" {
		t.Errorf("uploaded document status = %q, want it to stay uploaded", upload)
	}
	if upload, _, _ := documentStatuses(t, pool, failed.ID); upload != "failed" {
		t.Errorf("failed document status = %q, want it to stay failed", upload)
	}
}

func TestGetByIDScopesReadsToTheOwner(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "owner@example.com")
	otherID := seedUser(t, pool, "other@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, ownerID, "private.pdf")

	read, err := repository.GetByID(ctx, ownerID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() for the owner error = %v", err)
	}
	if read.ID != document.ID {
		t.Errorf("GetByID() id = %s, want %s", read.ID, document.ID)
	}

	if _, err := repository.GetByID(ctx, otherID, document.ID); err == nil {
		t.Error("GetByID() for another user error = nil, want not found")
	} else if !isNotFound(err) {
		t.Errorf("GetByID() for another user error = %v, want documents.ErrNotFound", err)
	}
	if _, err := repository.GetByID(ctx, ownerID, uuid.New()); err == nil {
		t.Error("GetByID() for an unknown document error = nil, want not found")
	} else if !isNotFound(err) {
		t.Errorf("GetByID() for an unknown document error = %v, want documents.ErrNotFound", err)
	}
}

func TestMarkTransitionsScopeToTheOwner(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "transition-owner@example.com")
	otherID := seedUser(t, pool, "transition-other@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, ownerID, "owned.pdf")

	if applied, err := repository.MarkFailed(ctx, otherID, document.ID); err != nil || applied {
		t.Errorf("MarkFailed() for another user = (%v, %v), want (false, no error)", applied, err)
	}
	if upload, _, _ := documentStatuses(t, pool, document.ID); upload != "uploading" {
		t.Errorf("upload status = %q, want it left uploading by another user", upload)
	}
}

func TestMarkExtractingMovesTheDocumentIntoTheExtractionStage(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "extracting@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "extracting.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}

	applied, err := repository.MarkExtracting(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	if !applied {
		t.Fatal("MarkExtracting() = false, want the transition to apply")
	}
	if upload, processing, _ := documentStatuses(t, pool, document.ID); upload != "uploaded" || processing != "extracting" {
		t.Errorf("stored lifecycles = (%q, %q), want (uploaded, extracting)", upload, processing)
	}

	// An attempt that already reached the extraction stage re-enters it, because summarisation has not run yet.
	applied, err = repository.MarkExtracting(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("MarkExtracting() repeated error = %v", err)
	}
	if !applied {
		t.Error("MarkExtracting() repeated = false, want the extraction stage re-entered")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want extracting", processing)
	}
}

func TestMarkExtractingLeavesAnUploadThatHasNotSettled(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "still-uploading@example.com")
	ctx := context.Background()
	// A reserved upload has no stored object yet, so it stays on the pending placeholder.
	document := reserveTestDocument(t, repository, userID, "still-uploading.pdf")

	if applied, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil || applied {
		t.Errorf("MarkExtracting() on an uploading document = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want it left pending", processing)
	}
}

func TestMarkExtractingLeavesADocumentUnderDeletion(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "extracting-deleting@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "extracting-deleting.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	markDeleting(t, pool, document.ID)

	if applied, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil || applied {
		t.Errorf("MarkExtracting() on a document under deletion = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want the status columns of a deleting document untouched", processing)
	}
}

func TestMarkExtractingLeavesADocumentPastTheExtractionStage(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "extracting-terminal@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "extracting-terminal.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	failProcessingStatus(t, pool, document.ID)

	if applied, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil || applied {
		t.Errorf("MarkExtracting() on a failed document = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "failed" {
		t.Errorf("processing status = %q, want it left failed", processing)
	}
}

func TestMarkExtractingScopesTheTransitionToTheOwner(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "extracting-owner@example.com")
	otherID := seedUser(t, pool, "extracting-other@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, ownerID, "extracting-owned.pdf")
	if _, err := repository.MarkUploaded(ctx, ownerID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}

	if applied, err := repository.MarkExtracting(ctx, otherID, document.ID); err != nil || applied {
		t.Errorf("MarkExtracting() for another user = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want it left pending for another user", processing)
	}
}

func TestMarkExtractingGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	// The empty pool field proves the guard answers before any statement is issued.
	repository := &Repository{}

	if _, err := repository.MarkExtracting(context.Background(), uuid.Nil, uuid.New()); err == nil {
		t.Error("MarkExtracting() without a user id error = nil, want a rejection")
	}
	if _, err := repository.MarkExtracting(context.Background(), uuid.New(), uuid.Nil); err == nil {
		t.Error("MarkExtracting() without a document id error = nil, want a rejection")
	}
}

func TestMarkExtractingKeepsADocumentThatAlreadySummarizes(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "retry-summarizing@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "retry-summarizing.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	if _, err := repository.MarkSummarizing(ctx, userID, document.ID); err != nil {
		t.Fatalf("MarkSummarizing() error = %v", err)
	}

	// An attempt whose extraction result is already stored re-enters the attempt where it left off, so a retry never regresses the document onto an earlier stage.
	applied, err := repository.MarkExtracting(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("MarkExtracting() repeated error = %v", err)
	}
	if !applied {
		t.Error("MarkExtracting() repeated = false, want the retry of a summarizing document to apply")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "summarizing" {
		t.Errorf("processing status = %q, want the retry left summarizing", processing)
	}
}

func TestMarkSummarizingMovesTheDocumentIntoTheSummarizationStage(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

	applied, err := repository.MarkSummarizing(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("MarkSummarizing() error = %v", err)
	}
	if !applied {
		t.Fatal("MarkSummarizing() = false, want the transition to apply")
	}
	if upload, processing, _ := documentStatuses(t, pool, document.ID); upload != "uploaded" || processing != "summarizing" {
		t.Errorf("stored lifecycles = (%q, %q), want (uploaded, summarizing)", upload, processing)
	}
	read, err := repository.GetByID(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after MarkSummarizing() error = %v", err)
	}
	if read.CompletedAt != nil {
		t.Errorf("completed_at = %v, want it kept NULL until the summary succeeds", read.CompletedAt)
	}

	// An attempt that already reached the summarization stage stays in it, because its extraction result is stored.
	applied, err = repository.MarkSummarizing(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("MarkSummarizing() repeated error = %v", err)
	}
	if !applied {
		t.Error("MarkSummarizing() repeated = false, want the summarization stage re-entered")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "summarizing" {
		t.Errorf("processing status = %q, want summarizing", processing)
	}
}

func TestMarkSummarizingLeavesATerminalDocument(t *testing.T) {
	for _, status := range []string{"completed", "failed"} {
		t.Run(status, func(t *testing.T) {
			pool := newDocumentTestPool(t)
			repository := newTestRepository(t, pool)
			userID := seedUser(t, pool, "summarizing-terminal-"+status+"@example.com")
			ctx := context.Background()
			document := reserveTestDocument(t, repository, userID, "summarizing-terminal.pdf")
			if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
				t.Fatalf("MarkUploaded() error = %v", err)
			}
			setProcessingStatus(t, pool, document.ID, status)

			if applied, err := repository.MarkSummarizing(ctx, userID, document.ID); err != nil || applied {
				t.Errorf("MarkSummarizing() on a %s document = (%v, %v), want (false, no error)", status, applied, err)
			}
			if _, processing, _ := documentStatuses(t, pool, document.ID); processing != status {
				t.Errorf("processing status = %q, want it left %s", processing, status)
			}
		})
	}
}

func TestMarkSummarizingLeavesAnUploadThatHasNotSettled(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing-uploading@example.com")
	ctx := context.Background()
	// A reserved upload has no stored object yet, so it stays on the pending placeholder.
	document := reserveTestDocument(t, repository, userID, "summarizing-uploading.pdf")

	if applied, err := repository.MarkSummarizing(ctx, userID, document.ID); err != nil || applied {
		t.Errorf("MarkSummarizing() on an uploading document = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want it left pending", processing)
	}
}

func TestMarkSummarizingLeavesADocumentUnderDeletion(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing-deleting@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing-deleting.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	markDeleting(t, pool, document.ID)

	if applied, err := repository.MarkSummarizing(ctx, userID, document.ID); err != nil || applied {
		t.Errorf("MarkSummarizing() on a document under deletion = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want the status columns of a deleting document untouched", processing)
	}
}

func TestMarkSummarizingScopesTheTransitionToTheOwner(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "summarizing-owner@example.com")
	otherID := seedUser(t, pool, "summarizing-other@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, ownerID, "summarizing-owned.pdf")
	if _, err := repository.MarkUploaded(ctx, ownerID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkExtracting(ctx, ownerID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

	if applied, err := repository.MarkSummarizing(ctx, otherID, document.ID); err != nil || applied {
		t.Errorf("MarkSummarizing() for another user = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want it left extracting for another user", processing)
	}
}

func TestMarkSummarizingGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	// The empty pool field proves the guard answers before any statement is issued.
	repository := &Repository{}

	if _, err := repository.MarkSummarizing(context.Background(), uuid.Nil, uuid.New()); err == nil {
		t.Error("MarkSummarizing() without a user id error = nil, want a rejection")
	}
	if _, err := repository.MarkSummarizing(context.Background(), uuid.New(), uuid.Nil); err == nil {
		t.Error("MarkSummarizing() without a document id error = nil, want a rejection")
	}
}

func TestCompleteProcessingCompletesASummarizingDocumentAndStampsItsTime(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "completing@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "completing.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	if _, err := repository.MarkSummarizing(ctx, userID, document.ID); err != nil {
		t.Fatalf("MarkSummarizing() error = %v", err)
	}

	if !completeProcessing(t, pool, repository, userID, document.ID) {
		t.Fatal("CompleteProcessing() = false, want the transition to apply")
	}
	upload, processing, _ := documentStatuses(t, pool, document.ID)
	if upload != "uploaded" || processing != "completed" {
		t.Errorf("stored lifecycles = (%q, %q), want (uploaded, completed)", upload, processing)
	}
	read, err := repository.GetByID(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after CompleteProcessing() error = %v", err)
	}
	if read.CompletedAt == nil {
		t.Error("completed_at = nil, want the completion stamped with the transition")
	}

	// The completed state is terminal, so a second write of the same transaction changes nothing.
	if completeProcessing(t, pool, repository, userID, document.ID) {
		t.Error("CompleteProcessing() repeated = true, want a completed document left terminal")
	}
}

func TestCompleteProcessingLeavesADocumentThatNeverSummarized(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "completing-extracting@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "completing-extracting.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

	// Extraction content alone never completes a document, because the specification requires the summarization stage to have run.
	if completeProcessing(t, pool, repository, userID, document.ID) {
		t.Error("CompleteProcessing() = true, want a document still extracting refused")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want it left extracting", processing)
	}
	read, err := repository.GetByID(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after the refused CompleteProcessing() error = %v", err)
	}
	if read.CompletedAt != nil {
		t.Errorf("completed_at = %v, want it kept NULL", read.CompletedAt)
	}
}

func TestCompleteProcessingRefusesADocumentUnderDeletion(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "completing-deleting@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "completing-deleting.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := repository.MarkExtracting(ctx, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	markDeleting(t, pool, document.ID)

	if completeProcessing(t, pool, repository, userID, document.ID) {
		t.Error("CompleteProcessing() = true, want a document under deletion left untouched")
	}
	if _, processing, deletion := documentStatuses(t, pool, document.ID); processing != "extracting" || deletion != "deleting" {
		t.Errorf("stored lifecycles = (%q, %q), want (extracting, deleting)", processing, deletion)
	}
}

func TestCompleteProcessingGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	// The empty pool field proves the guard answers before any statement is issued.
	repository := &Repository{}

	if _, err := repository.CompleteProcessing(context.Background(), nil, uuid.Nil, uuid.New()); err == nil {
		t.Error("CompleteProcessing() without a user id error = nil, want a rejection")
	}
	if _, err := repository.CompleteProcessing(context.Background(), nil, uuid.New(), uuid.Nil); err == nil {
		t.Error("CompleteProcessing() without a document id error = nil, want a rejection")
	}
}

// completeProcessing runs the guarded completion write inside one transaction, the way the success transaction does.
func completeProcessing(t *testing.T, pool *pgxpool.Pool, repository *Repository, userID, documentID uuid.UUID) bool {
	t.Helper()

	var applied bool
	err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		applied, err = repository.CompleteProcessing(context.Background(), tx, userID, documentID)

		return err
	})
	if err != nil {
		t.Fatalf("CompleteProcessing() error = %v", err)
	}

	return applied
}

// setProcessingStatus moves a row onto the processing state a case names.
func setProcessingStatus(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID, status string) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"UPDATE documents SET processing_status = $2 WHERE id = $1",
		documentID,
		status,
	); err != nil {
		t.Fatalf("set the processing status of document %s to %s error = %v", documentID, status, err)
	}
}

// failProcessingStatus moves a row into the terminal processing state, the way an exhausted job does.
func failProcessingStatus(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	setProcessingStatus(t, pool, documentID, "failed")
}

// newTestRepository builds the repository under test over an established pool.
func newTestRepository(t *testing.T, pool *pgxpool.Pool) *Repository {
	t.Helper()

	repository, err := NewRepository(pool)
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}

	return repository
}

// newDocumentTestPool creates a dedicated database on the test server, applies the repository migrations to it, and drops it afterwards.
func newDocumentTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	baseURL := os.Getenv("TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	ctx := context.Background()

	adminPool, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Fatalf("pgxpool.New() for database creation error = %v", err)
	}
	defer adminPool.Close()

	name := "document_repository_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	// PostgreSQL cannot parameterize DDL, and the name is generated in-process from a UUID, never user input.
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create document repository test database %s error = %v", name, err)
	}

	poolConfig, err := pgxpool.ParseConfig(baseURL)
	if err != nil {
		t.Fatalf("parse test database configuration error = %v", err)
	}
	poolConfig.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatalf("create pool for %s error = %v", name, err)
	}

	t.Cleanup(func() {
		pool.Close()
		dropTestDatabase(t, baseURL, name)
	})

	applyRepositoryMigrations(t, pool)

	return pool
}

// dropTestDatabase removes the scratch database a test created, terminating any connection still attached to it.
func dropTestDatabase(t *testing.T, baseURL, name string) {
	t.Helper()

	ctx := context.Background()

	pool, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Errorf("reconnect to drop test database %s error = %v", name, err)
		return
	}
	defer pool.Close()

	if _, err := pool.Exec(
		ctx,
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()",
		name,
	); err != nil {
		t.Errorf("terminate connections to %s error = %v", name, err)
	}
	// PostgreSQL cannot parameterize DDL, and the name is generated in-process from a UUID, never user input.
	if _, err := pool.Exec(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Errorf("drop test database %s error = %v", name, err)
	}
}

// applyRepositoryMigrations brings the scratch database to the latest repository migration.
func applyRepositoryMigrations(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close migration database handle error = %v", err)
		}
	})

	provider, err := goose.NewProvider(
		goose.DialectPostgres,
		db,
		os.DirFS(integrationMigrationsDir),
		goose.WithLogger(goose.NopLogger()),
	)
	if err != nil {
		t.Fatalf("goose.NewProvider() error = %v", err)
	}
	t.Cleanup(func() {
		if err := provider.Close(); err != nil {
			t.Errorf("close migration provider error = %v", err)
		}
	})

	if _, err := provider.Up(context.Background()); err != nil {
		t.Fatalf("apply migrations error = %v", err)
	}
}

// seedUser inserts a user the document rows can reference.
func seedUser(t *testing.T, pool *pgxpool.Pool, email string) uuid.UUID {
	t.Helper()

	id := uuid.New()
	if _, err := pool.Exec(
		context.Background(),
		"INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)",
		id, email, "argon2id-placeholder-hash",
	); err != nil {
		t.Fatalf("insert user error = %v", err)
	}

	return id
}

// reserveTestDocument reserves an upload for userID and fails the test when the row cannot be created.
func reserveTestDocument(t *testing.T, repository *Repository, userID uuid.UUID, filename string) *Document {
	t.Helper()

	document, err := repository.Reserve(context.Background(), ReserveParams{
		UserID:           userID,
		OriginalFilename: filename,
		MIMEType:         "application/pdf",
		FileExtension:    "pdf",
		FileSizeBytes:    1024,
	})
	if err != nil {
		t.Fatalf("Reserve() error = %v", err)
	}

	return document
}

// documentStatuses reads the lifecycle columns straight from the table, so the assertions do not depend on the repository's own queries.
func documentStatuses(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) (upload, processing, deletion string) {
	t.Helper()

	err := pool.QueryRow(
		context.Background(),
		"SELECT upload_status, processing_status, deletion_status FROM documents WHERE id = $1",
		documentID,
	).Scan(&upload, &processing, &deletion)
	if err != nil {
		t.Fatalf("read document statuses error = %v", err)
	}

	return upload, processing, deletion
}

// countDocuments reads the number of stored document rows.
func countDocuments(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()

	var rows int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM documents").Scan(&rows); err != nil {
		t.Fatalf("count documents error = %v", err)
	}

	return rows
}

// isNotFound reports whether err is the repository's not-found answer.
func isNotFound(err error) bool {
	return errors.Is(err, ErrNotFound)
}

func TestListByUserReturnsOnlyActiveDocumentsOrderedNewestFirst(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "list@example.com")
	ctx := context.Background()

	first := reserveTestDocument(t, repository, userID, "first.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, first.ID, 1024, storedDigest); err != nil {
		t.Fatalf("MarkUploaded first error = %v", err)
	}

	second := reserveTestDocument(t, repository, userID, "second.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, second.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded second error = %v", err)
	}

	third := reserveTestDocument(t, repository, userID, "third.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, third.ID, 4096, storedDigest); err != nil {
		t.Fatalf("MarkUploaded third error = %v", err)
	}
	markDeleting(t, pool, third.ID)

	otherID := seedUser(t, pool, "other@example.com")
	reserveTestDocument(t, repository, otherID, "other.pdf")

	documents, err := repository.ListByUser(ctx, userID)
	if err != nil {
		t.Fatalf("ListByUser() error = %v", err)
	}

	if len(documents) != 2 {
		t.Fatalf("ListByUser() returned %d documents, want 2", len(documents))
	}

	if documents[0].ID != second.ID || documents[1].ID != first.ID {
		t.Errorf("ListByUser() order = [%s, %s], want [%s, %s] (newest first)",
			documents[0].ID, documents[1].ID, second.ID, first.ID)
	}

	for _, doc := range documents {
		if doc.DeletionStatus != "active" {
			t.Errorf("document %s deletion_status = %q, want active", doc.ID, doc.DeletionStatus)
		}
		if doc.CompletedAt != nil {
			t.Errorf("document %s completed_at = %v, want nil", doc.ID, doc.CompletedAt)
		}
		if doc.StorageKey == "" {
			t.Errorf("document %s storage_key is empty", doc.ID)
		}
	}
}

func TestListByUserExcludesDeletingDocuments(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "list-deleting@example.com")
	ctx := context.Background()

	active := reserveTestDocument(t, repository, userID, "active.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, active.ID, 1024, storedDigest); err != nil {
		t.Fatalf("MarkUploaded error = %v", err)
	}

	deleting := reserveTestDocument(t, repository, userID, "deleting.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, deleting.ID, 1024, storedDigest); err != nil {
		t.Fatalf("MarkUploaded error = %v", err)
	}
	markDeleting(t, pool, deleting.ID)

	documents, err := repository.ListByUser(ctx, userID)
	if err != nil {
		t.Fatalf("ListByUser() error = %v", err)
	}

	if len(documents) != 1 {
		t.Fatalf("ListByUser() returned %d documents, want 1", len(documents))
	}
	if documents[0].ID != active.ID {
		t.Errorf("ListByUser() returned %s, want %s", documents[0].ID, active.ID)
	}
}

func TestListByUserScopesToOwner(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "list-owner@example.com")
	otherID := seedUser(t, pool, "list-other@example.com")
	ctx := context.Background()

	reserveTestDocument(t, repository, ownerID, "owner.pdf")
	reserveTestDocument(t, repository, otherID, "other.pdf")

	ownerDocs, err := repository.ListByUser(ctx, ownerID)
	if err != nil {
		t.Fatalf("ListByUser() for owner error = %v", err)
	}
	if len(ownerDocs) != 1 {
		t.Errorf("owner documents = %d, want 1", len(ownerDocs))
	}

	otherDocs, err := repository.ListByUser(ctx, otherID)
	if err != nil {
		t.Fatalf("ListByUser() for other error = %v", err)
	}
	if len(otherDocs) != 1 {
		t.Errorf("other documents = %d, want 1", len(otherDocs))
	}
	if otherDocs[0].ID == ownerDocs[0].ID {
		t.Error("other user's list returned owner's document")
	}
}

func TestListByUserReturnsEmptyForNoDocuments(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "empty@example.com")
	ctx := context.Background()

	documents, err := repository.ListByUser(ctx, userID)
	if err != nil {
		t.Fatalf("ListByUser() error = %v", err)
	}

	if len(documents) != 0 {
		t.Errorf("ListByUser() returned %d documents, want 0", len(documents))
	}
}

func TestListByUserGuardsMissingUserID(t *testing.T) {
	repository := &Repository{}

	if _, err := repository.ListByUser(context.Background(), uuid.Nil); err == nil {
		t.Error("ListByUser() without user id error = nil, want a rejection")
	}
}
