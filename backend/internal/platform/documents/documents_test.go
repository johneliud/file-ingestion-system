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

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/contents"
	"github.com/johneliud/file-ingestion-system/backend/internal/validation"
)

const (
	integrationMigrationsDir = "../../../migrations"

	storedDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

var testLeaseToken = uuid.MustParse("44444444-4444-4444-4444-444444444444")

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

func TestRequestDeletionMovesEligibleOwnedDocumentsIntoDeletion(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, ctx context.Context, pool *pgxpool.Pool, repository *Repository, userID, documentID uuid.UUID)
	}{
		{
			name: "an uploaded completed document",
			setup: func(t *testing.T, ctx context.Context, pool *pgxpool.Pool, repository *Repository, userID, documentID uuid.UUID) {
				t.Helper()
				if _, err := repository.MarkUploaded(ctx, userID, documentID, 2048, storedDigest); err != nil {
					t.Fatalf("MarkUploaded() error = %v", err)
				}
				if _, err := pool.Exec(ctx,
					"UPDATE documents SET processing_status = 'completed', completed_at = now() WHERE id = $1",
					documentID); err != nil {
					t.Fatalf("mark the document completed error = %v", err)
				}
			},
		},
		{
			name: "a failed upload",
			setup: func(t *testing.T, ctx context.Context, _ *pgxpool.Pool, repository *Repository, userID, documentID uuid.UUID) {
				t.Helper()
				if _, err := repository.MarkFailed(ctx, userID, documentID); err != nil {
					t.Fatalf("MarkFailed() error = %v", err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := newDocumentTestPool(t)
			repository := newTestRepository(t, pool)
			userID := seedUser(t, pool, "deletion@example.com")
			ctx := context.Background()
			document := reserveTestDocument(t, repository, userID, "deletion.pdf")
			test.setup(t, ctx, pool, repository, userID, document.ID)

			before, err := repository.GetByID(ctx, userID, document.ID)
			if err != nil {
				t.Fatalf("GetByID() before deletion error = %v", err)
			}

			applied, err := repository.RequestDeletion(ctx, userID, document.ID)
			if err != nil {
				t.Fatalf("RequestDeletion() error = %v", err)
			}
			if !applied {
				t.Fatal("RequestDeletion() = false, want the transition to apply")
			}

			if upload, processing, deletion := documentStatuses(t, pool, document.ID); upload != before.UploadStatus || processing != before.ProcessingStatus || deletion != "deleting" {
				t.Errorf("stored lifecycles = (%q, %q, %q), want (%q, %q, deleting)",
					upload, processing, deletion, before.UploadStatus, before.ProcessingStatus)
			}
			read, err := repository.GetByID(ctx, userID, document.ID)
			if err != nil {
				t.Fatalf("GetByID() after deletion error = %v", err)
			}
			if read.DeletionStatus != "deleting" || read.UploadStatus != before.UploadStatus ||
				read.ProcessingStatus != before.ProcessingStatus {
				t.Errorf("read lifecycles = (%q, %q, %q), want (deleting, %q, %q)",
					read.DeletionStatus, read.UploadStatus, read.ProcessingStatus, before.UploadStatus, before.ProcessingStatus)
			}
			if (before.CompletedAt == nil) != (read.CompletedAt == nil) ||
				(before.CompletedAt != nil && !before.CompletedAt.Equal(*read.CompletedAt)) {
				t.Errorf("completed_at = %v, want %v left untouched", read.CompletedAt, before.CompletedAt)
			}
			if keys := cleanupJobStorageKeys(t, pool, document.ID); len(keys) != 1 || keys[0] != document.StorageKey {
				t.Errorf("cleanup job storage keys = %v, want [%q]", keys, document.StorageKey)
			}

			repeated, err := repository.RequestDeletion(ctx, userID, document.ID)
			if err != nil {
				t.Fatalf("RequestDeletion() repeated error = %v", err)
			}
			if repeated {
				t.Error("RequestDeletion() repeated = true, want an already deleting document to be a no-op")
			}
			if keys := cleanupJobStorageKeys(t, pool, document.ID); len(keys) != 1 || keys[0] != document.StorageKey {
				t.Errorf("cleanup job storage keys = %v after repeat, want exactly one [%q]", keys, document.StorageKey)
			}

			listed, err := repository.ListByUser(ctx, userID)
			if err != nil {
				t.Fatalf("ListByUser() after deletion error = %v", err)
			}
			if len(listed) != 0 {
				t.Errorf("ListByUser() returned %d documents, want a document under deletion excluded", len(listed))
			}
		})
	}
}

func TestRequestDeletionRejectsAnUploadingDocument(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "deletion-uploading@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "deletion-uploading.pdf")

	applied, err := repository.RequestDeletion(ctx, userID, document.ID)
	if !errors.Is(err, ErrUploadInProgress) {
		t.Fatalf("RequestDeletion() error = %v, want ErrUploadInProgress", err)
	}
	if applied {
		t.Error("RequestDeletion() = true, want an uploading document refused")
	}

	upload, processing, deletion := documentStatuses(t, pool, document.ID)
	if upload != "uploading" || processing != "pending" || deletion != "active" {
		t.Errorf("stored lifecycles = (%q, %q, %q), want (uploading, pending, active)", upload, processing, deletion)
	}
	if keys := cleanupJobStorageKeys(t, pool, document.ID); len(keys) != 0 {
		t.Errorf("cleanup job storage keys = %v, want none", keys)
	}
}

func TestRequestDeletionScopesToTheOwner(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "deletion-owner@example.com")
	otherID := seedUser(t, pool, "deletion-other@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, ownerID, "deletion-owned.pdf")
	if _, err := repository.MarkUploaded(ctx, ownerID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}

	if applied, err := repository.RequestDeletion(ctx, otherID, document.ID); !errors.Is(err, ErrNotFound) || applied {
		t.Errorf("RequestDeletion() for another user = (%v, %v), want (false, ErrNotFound)", applied, err)
	}
	if applied, err := repository.RequestDeletion(ctx, ownerID, uuid.New()); !errors.Is(err, ErrNotFound) || applied {
		t.Errorf("RequestDeletion() for an unknown document = (%v, %v), want (false, ErrNotFound)", applied, err)
	}

	if upload, processing, deletion := documentStatuses(t, pool, document.ID); upload != "uploaded" || processing != "pending" || deletion != "active" {
		t.Errorf("stored lifecycles = (%q, %q, %q), want (uploaded, pending, active)", upload, processing, deletion)
	}
	if keys := cleanupJobStorageKeys(t, pool, document.ID); len(keys) != 0 {
		t.Errorf("cleanup job storage keys = %v, want none", keys)
	}
}

func TestRequestDeletionGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	repository := &Repository{}

	if _, err := repository.RequestDeletion(context.Background(), uuid.Nil, uuid.New()); err == nil {
		t.Error("RequestDeletion() without a user id error = nil, want a rejection")
	}
	if _, err := repository.RequestDeletion(context.Background(), uuid.New(), uuid.Nil); err == nil {
		t.Error("RequestDeletion() without a document id error = nil, want a rejection")
	}
}

func TestRequestDeletionRollsBackWhenTheCleanupJobCannotBeRecorded(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "deletion-rollback@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "deletion-rollback.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := pool.Exec(ctx,
		"ALTER TABLE document_cleanup_jobs ADD CONSTRAINT reject_cleanup_jobs CHECK (storage_key = '')",
	); err != nil {
		t.Fatalf("reject cleanup job inserts error = %v", err)
	}

	applied, err := repository.RequestDeletion(ctx, userID, document.ID)
	if err == nil {
		t.Fatal("RequestDeletion() error = nil, want the cleanup job failure reported")
	}
	if applied {
		t.Error("RequestDeletion() = true, want the failed transaction reported as unapplied")
	}

	upload, processing, deletion := documentStatuses(t, pool, document.ID)
	if upload != "uploaded" || processing != "pending" || deletion != "active" {
		t.Errorf("stored lifecycles = (%q, %q, %q), want (uploaded, pending, active) after rollback", upload, processing, deletion)
	}
	if keys := cleanupJobStorageKeys(t, pool, document.ID); len(keys) != 0 {
		t.Errorf("cleanup job storage keys = %v, want none", keys)
	}
}

func TestRequestDeletionLetsOnlyOneConcurrentRequestApply(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "deletion-concurrent@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "deletion-concurrent.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}

	const callers = 2
	type outcome struct {
		applied bool
		err     error
	}
	start := make(chan struct{})
	outcomes := make(chan outcome, callers)
	for range callers {
		go func() {
			<-start
			applied, err := repository.RequestDeletion(ctx, userID, document.ID)
			outcomes <- outcome{applied: applied, err: err}
		}()
	}
	close(start)

	var appliedCount int
	for range callers {
		result := <-outcomes
		if result.err != nil {
			t.Fatalf("RequestDeletion() error = %v", result.err)
		}
		if result.applied {
			appliedCount++
		}
	}
	if appliedCount != 1 {
		t.Errorf("applied concurrent requests = %d, want exactly one transition", appliedCount)
	}
	if _, _, deletion := documentStatuses(t, pool, document.ID); deletion != "deleting" {
		t.Errorf("deletion status = %q, want deleting", deletion)
	}
	if keys := cleanupJobStorageKeys(t, pool, document.ID); len(keys) != 1 || keys[0] != document.StorageKey {
		t.Errorf("cleanup job storage keys = %v, want one [%q]", keys, document.StorageKey)
	}
}

func TestEnforceRetentionExcludesDocumentsAlreadyDeleting(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "retention-deleting@example.com")
	ctx := context.Background()

	active := reserveTestDocument(t, repository, userID, "active-completed.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, active.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() active error = %v", err)
	}
	if _, err := pool.Exec(ctx,
		"UPDATE documents SET processing_status = 'completed', completed_at = now() - interval '2 hours' WHERE id = $1",
		active.ID); err != nil {
		t.Fatalf("mark active document completed error = %v", err)
	}

	deleting := reserveTestDocument(t, repository, userID, "deleting-completed.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, deleting.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() deleting error = %v", err)
	}
	if _, err := pool.Exec(ctx,
		"UPDATE documents SET processing_status = 'completed', completed_at = now() - interval '1 hour' WHERE id = $1",
		deleting.ID); err != nil {
		t.Fatalf("mark deleting document completed error = %v", err)
	}
	markDeleting(t, pool, deleting.ID)

	var moved int
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		moved, err = repository.EnforceRetention(ctx, tx, userID, 1)
		return err
	}); err != nil {
		t.Fatalf("EnforceRetention() error = %v", err)
	}
	if moved != 0 {
		t.Errorf("EnforceRetention() moved = %d, want 0 because the only other completed document is already deleting", moved)
	}
	if _, _, deletion := documentStatuses(t, pool, active.ID); deletion != "active" {
		t.Errorf("active document deletion status = %q, want active", deletion)
	}
	if _, _, deletion := documentStatuses(t, pool, deleting.ID); deletion != "deleting" {
		t.Errorf("deleting document deletion status = %q, want deleting", deletion)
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

	applied, err := startExtraction(t, pool, repository, userID, document.ID)
	if err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	if !applied {
		t.Fatal("MarkExtracting() = false, want the transition to apply")
	}
	if upload, processing, _ := documentStatuses(t, pool, document.ID); upload != "uploaded" || processing != "extracting" {
		t.Errorf("stored lifecycles = (%q, %q), want (uploaded, extracting)", upload, processing)
	}

	applied, err = startExtraction(t, pool, repository, userID, document.ID)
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
	document := reserveTestDocument(t, repository, userID, "still-uploading.pdf")

	if applied, err := startExtraction(t, pool, repository, userID, document.ID); err != nil || applied {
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

	if applied, err := startExtraction(t, pool, repository, userID, document.ID); err != nil || applied {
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

	if applied, err := startExtraction(t, pool, repository, userID, document.ID); err != nil || applied {
		t.Errorf("MarkExtracting() on a failed document = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "failed" {
		t.Errorf("processing status = %q, want it left failed", processing)
	}
}

func TestMarkExtractingLeavesADocumentWhoseLeaseMovedOn(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "extracting-stale@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "extracting-stale.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	seedRunningJob(t, pool, document.ID, testLeaseToken)

	if applied, err := repository.MarkExtracting(ctx, userID, document.ID, uuid.New()); err != nil || applied {
		t.Errorf("MarkExtracting() with a stale lease = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want it left pending for a stale worker", processing)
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

	if applied, err := startExtraction(t, pool, repository, otherID, document.ID); err != nil || applied {
		t.Errorf("MarkExtracting() for another user = (%v, %v), want (false, no error)", applied, err)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want it left pending for another user", processing)
	}
}

func TestMarkExtractingGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	repository := &Repository{}

	if _, err := repository.MarkExtracting(context.Background(), uuid.Nil, uuid.New(), uuid.New()); err == nil {
		t.Error("MarkExtracting() without a user id error = nil, want a rejection")
	}
	if _, err := repository.MarkExtracting(context.Background(), uuid.New(), uuid.Nil, uuid.New()); err == nil {
		t.Error("MarkExtracting() without a document id error = nil, want a rejection")
	}
	if _, err := repository.MarkExtracting(context.Background(), uuid.New(), uuid.New(), uuid.Nil); err == nil {
		t.Error("MarkExtracting() without a lease token error = nil, want a rejection")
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
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	if _, err := finishExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("CompleteExtraction() error = %v", err)
	}

	applied, err := startExtraction(t, pool, repository, userID, document.ID)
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

func TestCompleteExtractionMovesTheDocumentIntoSummarization(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

	var calls int
	complete := func(_ context.Context, tx pgx.Tx) error {
		calls++
		if tx == nil {
			t.Error("CompleteExtraction() callback tx = nil, want the caller's transaction")
		}

		return nil
	}
	applied, err := repository.CompleteExtraction(ctx, userID, document.ID, testLeaseToken, complete)
	if err != nil {
		t.Fatalf("CompleteExtraction() error = %v", err)
	}
	if !applied {
		t.Fatal("CompleteExtraction() = false, want the transition to apply")
	}
	if calls != 1 {
		t.Errorf("CompleteExtraction() callback calls = %d, want once", calls)
	}
	if upload, processing, _ := documentStatuses(t, pool, document.ID); upload != "uploaded" || processing != "summarizing" {
		t.Errorf("stored lifecycles = (%q, %q), want (uploaded, summarizing)", upload, processing)
	}
	read, err := repository.GetByID(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("GetByID() after CompleteExtraction() error = %v", err)
	}
	if read.CompletedAt != nil {
		t.Errorf("completed_at = %v, want it kept NULL until the summary succeeds", read.CompletedAt)
	}

	applied, err = repository.CompleteExtraction(ctx, userID, document.ID, testLeaseToken, complete)
	if err != nil {
		t.Fatalf("CompleteExtraction() repeated error = %v", err)
	}
	if !applied {
		t.Error("CompleteExtraction() repeated = false, want the summarization stage re-entered")
	}
	if calls != 2 {
		t.Errorf("CompleteExtraction() callback calls = %d, want the repeated write to run it again", calls)
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "summarizing" {
		t.Errorf("processing status = %q, want summarizing", processing)
	}
}

func TestCompleteExtractionRollsBackWhenTheCompanionWriteFails(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing-rollback@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing-rollback.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

	writeErr := errors.New("the content write failed")
	applied, err := repository.CompleteExtraction(ctx, userID, document.ID, testLeaseToken,
		func(context.Context, pgx.Tx) error { return writeErr })
	if !errors.Is(err, writeErr) {
		t.Fatalf("CompleteExtraction() error = %v, want the companion write failure", err)
	}
	if applied {
		t.Error("CompleteExtraction() = true, want the failed transaction reported as unapplied")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want the transition left extracting after the rollback", processing)
	}
}

func TestCompleteExtractionRollsBackTheReplacedContentAndStatusTogether(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	contentRepository, err := contents.NewRepository(pool)
	if err != nil {
		t.Fatalf("contents.NewRepository() error = %v", err)
	}
	userID := seedUser(t, pool, "summarizing-atomic-rollback@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing-atomic-rollback.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if err := contentRepository.Save(ctx, userID, document.ID, contents.SaveParams{
		Extractor: "txt",
		Chunks:    []contents.ExtractedChunk{{Text: "prior content"}},
	}); err != nil {
		t.Fatalf("Save() prior content error = %v", err)
	}
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

	writeErr := errors.New("the transaction failed after the content write")
	applied, err := repository.CompleteExtraction(ctx, userID, document.ID, testLeaseToken,
		func(ctx context.Context, tx pgx.Tx) error {
			if err := contentRepository.SaveInTx(ctx, tx, userID, document.ID, contents.SaveParams{
				Extractor: "pdf",
				Chunks:    []contents.ExtractedChunk{{Text: "replacement content"}},
			}); err != nil {
				return err
			}

			return writeErr
		})
	if !errors.Is(err, writeErr) {
		t.Fatalf("CompleteExtraction() error = %v, want the transaction failure", err)
	}
	if applied {
		t.Error("CompleteExtraction() = true, want the failed transaction reported as unapplied")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want the transition left extracting after the rollback", processing)
	}
	result, err := contentRepository.Read(ctx, userID, document.ID)
	if err != nil {
		t.Fatalf("Read() after the rolled back extraction completion error = %v", err)
	}
	if result.Extractor != "txt" || result.ChunkCount != 1 || len(result.Chunks) != 1 ||
		result.Chunks[0].Text != "prior content" {
		t.Errorf("stored result = (%q, %d chunks), want the prior txt result intact", result.Extractor, result.ChunkCount)
	}
}

func TestCompleteExtractionLeavesATerminalDocument(t *testing.T) {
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
			seedRunningJob(t, pool, document.ID, testLeaseToken)

			called := false
			applied, err := repository.CompleteExtraction(ctx, userID, document.ID, testLeaseToken,
				func(context.Context, pgx.Tx) error {
					called = true

					return nil
				})
			if err != nil || applied {
				t.Errorf("CompleteExtraction() on a %s document = (%v, %v), want (false, no error)", status, applied, err)
			}
			if called {
				t.Error("CompleteExtraction() ran the companion write for a terminal document")
			}
			if _, processing, _ := documentStatuses(t, pool, document.ID); processing != status {
				t.Errorf("processing status = %q, want it left %s", processing, status)
			}
		})
	}
}

func TestCompleteExtractionLeavesAnUploadThatHasNotSettled(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing-uploading@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing-uploading.pdf")
	seedRunningJob(t, pool, document.ID, testLeaseToken)

	called := false
	applied, err := repository.CompleteExtraction(ctx, userID, document.ID, testLeaseToken,
		func(context.Context, pgx.Tx) error {
			called = true

			return nil
		})
	if err != nil || applied {
		t.Errorf("CompleteExtraction() on an uploading document = (%v, %v), want (false, no error)", applied, err)
	}
	if called {
		t.Error("CompleteExtraction() ran the companion write for an uploading document")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want it left pending", processing)
	}
}

func TestCompleteExtractionLeavesADocumentUnderDeletion(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing-deleting@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing-deleting.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	markDeleting(t, pool, document.ID)

	called := false
	applied, err := repository.CompleteExtraction(ctx, userID, document.ID, testLeaseToken,
		func(context.Context, pgx.Tx) error {
			called = true

			return nil
		})
	if err != nil || applied {
		t.Errorf("CompleteExtraction() on a document under deletion = (%v, %v), want (false, no error)", applied, err)
	}
	if called {
		t.Error("CompleteExtraction() ran the companion write for a document under deletion")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want the status columns of a deleting document untouched", processing)
	}
}

func TestCompleteExtractionLeavesADocumentWhoseLeaseMovedOn(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing-stale@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing-stale.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

	called := false
	applied, err := repository.CompleteExtraction(ctx, userID, document.ID, uuid.New(),
		func(context.Context, pgx.Tx) error {
			called = true

			return nil
		})
	if err != nil || applied {
		t.Errorf("CompleteExtraction() with a stale lease = (%v, %v), want (false, no error)", applied, err)
	}
	if called {
		t.Error("CompleteExtraction() ran the companion write for a stale lease")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want it left extracting for a stale worker", processing)
	}
}

func TestCompleteExtractionLeavesADocumentWhoseJobIsNotRunning(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	userID := seedUser(t, pool, "summarizing-unleased@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, userID, "summarizing-unleased.pdf")
	if _, err := repository.MarkUploaded(ctx, userID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE processing_jobs SET status = 'queued' WHERE document_id = $1", document.ID); err != nil {
		t.Fatalf("release the processing job of document %s error = %v", document.ID, err)
	}

	called := false
	applied, err := repository.CompleteExtraction(ctx, userID, document.ID, testLeaseToken,
		func(context.Context, pgx.Tx) error {
			called = true

			return nil
		})
	if err != nil || applied {
		t.Errorf("CompleteExtraction() on a job no longer running = (%v, %v), want (false, no error)", applied, err)
	}
	if called {
		t.Error("CompleteExtraction() ran the companion write for a job no longer running")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want it left extracting for a job no longer running", processing)
	}
}

func TestCompleteExtractionScopesTheTransitionToTheOwner(t *testing.T) {
	pool := newDocumentTestPool(t)
	repository := newTestRepository(t, pool)
	ownerID := seedUser(t, pool, "summarizing-owner@example.com")
	otherID := seedUser(t, pool, "summarizing-other@example.com")
	ctx := context.Background()
	document := reserveTestDocument(t, repository, ownerID, "summarizing-owned.pdf")
	if _, err := repository.MarkUploaded(ctx, ownerID, document.ID, 2048, storedDigest); err != nil {
		t.Fatalf("MarkUploaded() error = %v", err)
	}
	if _, err := startExtraction(t, pool, repository, ownerID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

	called := false
	applied, err := repository.CompleteExtraction(ctx, otherID, document.ID, testLeaseToken,
		func(context.Context, pgx.Tx) error {
			called = true

			return nil
		})
	if err != nil || applied {
		t.Errorf("CompleteExtraction() for another user = (%v, %v), want (false, no error)", applied, err)
	}
	if called {
		t.Error("CompleteExtraction() ran the companion write for another user")
	}
	if _, processing, _ := documentStatuses(t, pool, document.ID); processing != "extracting" {
		t.Errorf("processing status = %q, want it left extracting for another user", processing)
	}
}

func TestCompleteExtractionGuardsMissingInputsBeforeItQueries(t *testing.T) {
	repository := &Repository{}
	complete := func(context.Context, pgx.Tx) error { return nil }

	if _, err := repository.CompleteExtraction(context.Background(), uuid.Nil, uuid.New(), uuid.New(), complete); err == nil {
		t.Error("CompleteExtraction() without a user id error = nil, want a rejection")
	}
	if _, err := repository.CompleteExtraction(context.Background(), uuid.New(), uuid.Nil, uuid.New(), complete); err == nil {
		t.Error("CompleteExtraction() without a document id error = nil, want a rejection")
	}
	if _, err := repository.CompleteExtraction(context.Background(), uuid.New(), uuid.New(), uuid.Nil, complete); err == nil {
		t.Error("CompleteExtraction() without a lease token error = nil, want a rejection")
	}
	if _, err := repository.CompleteExtraction(context.Background(), uuid.New(), uuid.New(), uuid.New(), nil); err == nil {
		t.Error("CompleteExtraction() without a companion write error = nil, want a rejection")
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
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}
	if _, err := finishExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("CompleteExtraction() error = %v", err)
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
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
		t.Fatalf("MarkExtracting() error = %v", err)
	}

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
	if _, err := startExtraction(t, pool, repository, userID, document.ID); err != nil {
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
	repository := &Repository{}

	if _, err := repository.CompleteProcessing(context.Background(), nil, uuid.Nil, uuid.New()); err == nil {
		t.Error("CompleteProcessing() without a user id error = nil, want a rejection")
	}
	if _, err := repository.CompleteProcessing(context.Background(), nil, uuid.New(), uuid.Nil); err == nil {
		t.Error("CompleteProcessing() without a document id error = nil, want a rejection")
	}
}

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

func failProcessingStatus(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	setProcessingStatus(t, pool, documentID, "failed")
}

func markDeleting(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	if _, err := pool.Exec(context.Background(),
		"UPDATE documents SET deletion_status = 'deleting', updated_at = now() WHERE id = $1", documentID); err != nil {
		t.Fatalf("markDeleting() error = %v", err)
	}
}

func newTestRepository(t *testing.T, pool *pgxpool.Pool) *Repository {
	t.Helper()

	repository, err := NewRepository(pool)
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}

	return repository
}

func seedRunningJob(t *testing.T, pool *pgxpool.Pool, documentID, leaseToken uuid.UUID) {
	t.Helper()

	if _, err := pool.Exec(context.Background(),
		`INSERT INTO processing_jobs (document_id, status, attempts, available_at, lease_token, lease_expires_at)
		 VALUES ($1, 'running', 1, now(), $2, now() + interval '2 minutes')
		 ON CONFLICT (document_id) DO UPDATE
		 SET status = 'running', lease_token = EXCLUDED.lease_token,
		     lease_expires_at = EXCLUDED.lease_expires_at`,
		documentID, leaseToken); err != nil {
		t.Fatalf("seed the running processing job of document %s error = %v", documentID, err)
	}
}

func startExtraction(t *testing.T, pool *pgxpool.Pool, repository *Repository, userID, documentID uuid.UUID) (bool, error) {
	t.Helper()
	seedRunningJob(t, pool, documentID, testLeaseToken)

	return repository.MarkExtracting(context.Background(), userID, documentID, testLeaseToken)
}

func finishExtraction(t *testing.T, pool *pgxpool.Pool, repository *Repository, userID, documentID uuid.UUID) (bool, error) {
	t.Helper()
	seedRunningJob(t, pool, documentID, testLeaseToken)

	return repository.CompleteExtraction(context.Background(), userID, documentID, testLeaseToken,
		func(context.Context, pgx.Tx) error { return nil })
}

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
	if _, err := pool.Exec(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Errorf("drop test database %s error = %v", name, err)
	}
}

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

func cleanupJobStorageKeys(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) []string {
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

func countDocuments(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()

	var rows int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM documents").Scan(&rows); err != nil {
		t.Fatalf("count documents error = %v", err)
	}

	return rows
}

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
