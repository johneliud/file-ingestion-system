package jobs

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
)

const (
	integrationMigrationsDir = "../../../migrations"

	storedDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	pdfExtension = ".pdf"

	claimTolerance = 5 * time.Second

	storedFileSizeBytes = 2048

	shortLeaseDuration = 30 * time.Second
)

func TestClaimReturnsTheEarliestEligibleJob(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "claim@example.com")

	first := seedQueuedJob(t, repository, seedEligibleDocument(t, pool, userID, "first.pdf"))
	second := seedQueuedJob(t, repository, seedEligibleDocument(t, pool, userID, "second.pdf"))
	ageJob(t, pool, first)

	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	if job.DocumentID != first.documentID {
		t.Errorf("Claim() document = %s, want the oldest job %s", job.DocumentID, first.documentID)
	}
	if job.UserID != userID || job.StorageKey != first.storageKey || job.FileExtension != pdfExtension {
		t.Errorf("Claim() job = (%s, %q, %q), want the owner, key and extension of the document",
			job.UserID, job.StorageKey, job.FileExtension)
	}
	if job.Attempt != 1 {
		t.Errorf("Claim() attempt = %d, want the claim to count its initial attempt", job.Attempt)
	}
	if job.LeaseToken == uuid.Nil || job.LeaseExpiresAt.IsZero() {
		t.Errorf("Claim() lease = (%s, %v), want a fresh token and expiration", job.LeaseToken, job.LeaseExpiresAt)
	}

	if remaining := remainingDelay(t, pool, job.DocumentID, "lease_expires_at"); !withinTolerance(remaining, testOptions().LeaseDuration) {
		t.Errorf("stored lease = %s from now, want %s from now", remaining, testOptions().LeaseDuration)
	}
	stored := storedJobOf(t, pool, job.DocumentID)
	if stored.status != "running" || stored.attempts != 1 || stored.leaseToken == nil {
		t.Errorf("stored job = (%q, attempt %d, lease %v), want (running, 1, a token)", stored.status, stored.attempts, stored.leaseToken)
	}
	if stored.maxAttempts != testOptions().MaxAttempts {
		t.Errorf("stored job attempt bound = %d, want %d", stored.maxAttempts, testOptions().MaxAttempts)
	}

	next, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() second error = %v", err)
	}
	if next.DocumentID != second.documentID {
		t.Errorf("Claim() second document = %s, want %s", next.DocumentID, second.documentID)
	}
	if next.LeaseToken == job.LeaseToken {
		t.Error("Claim() reused a lease token, want a fresh one per claim")
	}
}

func TestClaimReportsAnEmptyQueue(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)

	job, err := repository.Claim(context.Background())
	if !errors.Is(err, ErrNoEligibleJob) {
		t.Errorf("Claim() error = %v, want jobs.ErrNoEligibleJob", err)
	}
	if job != nil {
		t.Errorf("Claim() job = %+v, want none", job)
	}
}

func TestClaimNeverTakesAJobItsDocumentIsNotReadyFor(t *testing.T) {
	tests := []struct {
		name           string
		uploadStatus   string
		deletionStatus string
		available      bool
	}{
		{name: "an upload that is still streaming", uploadStatus: "uploading", deletionStatus: "active", available: true},
		{name: "an upload that failed", uploadStatus: "failed", deletionStatus: "active", available: true},
		{name: "a document under deletion", uploadStatus: "uploaded", deletionStatus: "deleting", available: true},
		{name: "a job whose retry delay has not elapsed", uploadStatus: "uploaded", deletionStatus: "active", available: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := newJobTestPool(t)
			repository := newTestRepository(t, pool)
			ctx := context.Background()
			userID := seedUser(t, pool, "ineligible@example.com")

			document := seedJobDocument(t, pool, userID, "ineligible.pdf", test.uploadStatus, test.deletionStatus)
			job := seedQueuedJob(t, repository, document)
			if test.available {
				releaseJob(t, pool, job)
			} else {
				delayJob(t, pool, job)
			}

			claimed, err := repository.Claim(ctx)
			if !errors.Is(err, ErrNoEligibleJob) {
				t.Errorf("Claim() = (%+v, %v), want no eligible job", claimed, err)
			}
			if stored := storedJobOf(t, pool, document.ID); stored.status != "queued" || stored.attempts != 0 || stored.leaseToken != nil {
				t.Errorf("stored job = (%q, attempt %d, lease %v), want it left queued and unleased",
					stored.status, stored.attempts, stored.leaseToken)
			}
		})
	}
}

func TestClaimLeavesAJobThatExhaustedItsAttempts(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "exhausted-queue@example.com")

	document := seedEligibleDocument(t, pool, userID, "exhausted-queue.pdf")
	job := seedQueuedJob(t, repository, document)
	releaseJob(t, pool, job)
	exhaustJobRow(t, pool, document.ID)

	if _, err := repository.Claim(ctx); !errors.Is(err, ErrNoEligibleJob) {
		t.Error("Claim() error = nil, want the exhausted row to stay outside the eligible queue")
	}
	if stored := storedJobOf(t, pool, document.ID); stored.attempts != stored.maxAttempts {
		t.Errorf("stored job attempts = %d, want the %d the case wrote", stored.attempts, stored.maxAttempts)
	}
}

func TestClaimSkipsTheRowAnotherWorkerHolds(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "locked@example.com")

	locked := seedQueuedJob(t, repository, seedEligibleDocument(t, pool, userID, "locked.pdf"))
	open := seedQueuedJob(t, repository, seedEligibleDocument(t, pool, userID, "open.pdf"))
	ageJob(t, pool, locked)
	holdJobLock(t, pool, locked)

	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	if job.DocumentID != open.documentID {
		t.Errorf("Claim() document = %s, want the unlocked job %s", job.DocumentID, open.documentID)
	}
}

func TestTwoWorkersClaimingTheSameQueueTakeDifferentJobs(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "concurrent@example.com")

	var queue []uuid.UUID
	for _, filename := range []string{"concurrent-one.pdf", "concurrent-two.pdf"} {
		document := seedEligibleDocument(t, pool, userID, filename)
		seedQueuedJob(t, repository, document)
		queue = append(queue, document.ID)
	}

	const claimers = 4
	type claim struct {
		documentID uuid.UUID
		err        error
	}
	claims := make(chan claim, claimers)
	release := make(chan struct{})
	for range claimers {
		go func() {
			<-release
			job, err := repository.Claim(ctx)
			switch {
			case err != nil:
				claims <- claim{err: err}
			default:
				claims <- claim{documentID: job.DocumentID}
			}
		}()
	}
	close(release)

	claimed := make(map[uuid.UUID]bool)
	for range claimers {
		outcome := <-claims
		switch {
		case outcome.err != nil:
			if !errors.Is(outcome.err, ErrNoEligibleJob) {
				t.Errorf("Claim() error = %v, want jobs.ErrNoEligibleJob", outcome.err)
			}
		case claimed[outcome.documentID]:
			t.Errorf("Claim() handed document %s to two workers", outcome.documentID)
		default:
			claimed[outcome.documentID] = true
		}
	}
	if len(claimed) != len(queue) {
		t.Errorf("claimed documents = %d of %d queued, want every job claimed exactly once", len(claimed), len(queue))
	}
	for _, documentID := range queue {
		if !claimed[documentID] {
			t.Errorf("document %s was never claimed", documentID)
		}
	}
}

func TestCompleteRequiresTheLeaseThatClaimedTheJob(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "complete@example.com")
	document := seedEligibleDocument(t, pool, userID, "complete.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	applied, err := repository.Complete(ctx, document.ID, uuid.New())
	if err != nil {
		t.Fatalf("Complete() with a stale token error = %v", err)
	}
	if applied {
		t.Error("Complete() with a stale token = true, want the guarded write to report nothing applied")
	}
	if stored := storedJobOf(t, pool, document.ID); stored.status != "running" {
		t.Errorf("job status = %q, want it left running by the rejected write", stored.status)
	}

	applied, err = repository.Complete(ctx, document.ID, job.LeaseToken)
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if !applied {
		t.Error("Complete() = false, want the lease holder's write to apply")
	}

	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "completed" {
		t.Errorf("job status = %q, want completed", stored.status)
	}
	if stored.leaseToken == nil || *stored.leaseToken != job.LeaseToken {
		t.Errorf("job lease = %v, want the token it completed under, for diagnostics", stored.leaseToken)
	}
	again, err := repository.Complete(ctx, document.ID, job.LeaseToken)
	if err != nil {
		t.Fatalf("Complete() repeated error = %v", err)
	}
	if again {
		t.Error("Complete() repeated = true, want the settled job to refuse the write")
	}
}

func shortLease(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	updateJobColumn(t, pool, documentID, "lease_expires_at = now() + interval '30 seconds'")
}

func TestRenewExtendsTheLeaseTheClaimAssigned(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "renew@example.com")
	document := seedEligibleDocument(t, pool, userID, "renew.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	shortLease(t, pool, document.ID)

	applied, err := repository.Renew(ctx, document.ID, job.LeaseToken)
	if err != nil {
		t.Fatalf("Renew() error = %v", err)
	}
	if !applied {
		t.Fatal("Renew() = false, want the lease holder's write to apply")
	}

	if remaining := remainingDelay(t, pool, document.ID, "lease_expires_at"); !withinTolerance(remaining, testOptions().LeaseDuration) {
		t.Errorf("renewed lease = %s from now, want %s from now", remaining, testOptions().LeaseDuration)
	}
	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "running" || stored.attempts != 1 {
		t.Errorf("stored job = (%q, attempt %d), want it left running with its attempt", stored.status, stored.attempts)
	}
	if stored.leaseToken == nil || *stored.leaseToken != job.LeaseToken {
		t.Errorf("stored lease = %v, want the token it was claimed with kept", stored.leaseToken)
	}
}

func TestRenewRefusesAWorkerWithoutTheCurrentLease(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "renew-stale@example.com")
	document := seedEligibleDocument(t, pool, userID, "renew-stale.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	shortLease(t, pool, document.ID)

	applied, err := repository.Renew(ctx, document.ID, uuid.New())
	if err != nil {
		t.Fatalf("Renew() with a stale token error = %v", err)
	}
	if applied {
		t.Error("Renew() with a stale token = true, want the guarded write to report nothing applied")
	}
	if remaining := remainingDelay(t, pool, document.ID, "lease_expires_at"); !withinTolerance(remaining, shortLeaseDuration) {
		t.Errorf("stored lease = %s from now, want it left at %s from now", remaining, shortLeaseDuration)
	}
	if stored := storedJobOf(t, pool, document.ID); stored.leaseToken == nil || *stored.leaseToken != job.LeaseToken {
		t.Errorf("stored lease = %v, want the token it was claimed with kept", stored.leaseToken)
	}
}

func TestRenewRefusesAJobThatLeftTheRunningState(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "renew-settled@example.com")
	document := seedEligibleDocument(t, pool, userID, "renew-settled.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	if _, err := repository.Complete(ctx, document.ID, job.LeaseToken); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}

	applied, err := repository.Renew(ctx, document.ID, job.LeaseToken)
	if err != nil {
		t.Fatalf("Renew() on a settled job error = %v", err)
	}
	if applied {
		t.Error("Renew() on a settled job = true, want the guarded write to report nothing applied")
	}
	if stored := storedJobOf(t, pool, document.ID); stored.status != "completed" {
		t.Errorf("job status = %q, want completed", stored.status)
	}
}

func TestRenewLeavesADocumentUnderDeletionUntouched(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "renew-deleting@example.com")
	document := seedEligibleDocument(t, pool, userID, "renew-deleting.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	markDeleting(t, pool, document.ID)
	shortLease(t, pool, document.ID)

	applied, err := repository.Renew(ctx, document.ID, job.LeaseToken)
	if err != nil {
		t.Fatalf("Renew() error = %v", err)
	}
	if applied {
		t.Error("Renew() = true, want a document under deletion to leave the lease to lapse")
	}
	if remaining := remainingDelay(t, pool, document.ID, "lease_expires_at"); !withinTolerance(remaining, shortLeaseDuration) {
		t.Errorf("stored lease = %s from now, want it left at %s from now", remaining, shortLeaseDuration)
	}
}

func TestCompleteLeavesADocumentUnderDeletionUntouched(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "complete-deleting@example.com")
	document := seedEligibleDocument(t, pool, userID, "complete-deleting.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	markDeleting(t, pool, document.ID)

	applied, err := repository.Complete(ctx, document.ID, job.LeaseToken)
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if applied {
		t.Error("Complete() = true, want a document under deletion to refuse the commit")
	}
	if stored := storedJobOf(t, pool, document.ID); stored.status != "running" {
		t.Errorf("job status = %q, want it left running for the recovery pass", stored.status)
	}
}

func TestFailRequeuesAJobThatStillHasAttempts(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "requeue@example.com")
	document := seedEligibleDocument(t, pool, userID, "requeue.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	cause := errors.New("extract page 4: malformed document")
	applied, err := repository.Fail(ctx, document.ID, job.LeaseToken, cause)
	if err != nil {
		t.Fatalf("Fail() error = %v", err)
	}
	if !applied {
		t.Fatal("Fail() = false, want the lease holder's write to apply")
	}

	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "queued" {
		t.Errorf("job status = %q, want queued", stored.status)
	}
	if stored.attempts != 1 {
		t.Errorf("job attempts = %d, want the failed attempt kept", stored.attempts)
	}
	if stored.leaseToken != nil || stored.leaseExpiresAt != nil {
		t.Errorf("job lease = (%v, %v), want it cleared", stored.leaseToken, stored.leaseExpiresAt)
	}
	if stored.lastError == nil || *stored.lastError != cause.Error() {
		t.Errorf("job last error = %v, want the recorded failure", stored.lastError)
	}
	if remaining := remainingDelay(t, pool, document.ID, "available_at"); !withinTolerance(remaining, testOptions().FirstRetryDelay) {
		t.Errorf("next attempt = %s from now, want %s from now", remaining, testOptions().FirstRetryDelay)
	}
	if processing := documentProcessingStatus(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want it untouched while attempts remain", processing)
	}

	releaseJob(t, pool, storedJobKey(t, pool, document.ID))
	requeued, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() after the requeue error = %v", err)
	}
	if requeued.DocumentID != document.ID || requeued.Attempt != 2 || requeued.LeaseToken == job.LeaseToken {
		t.Errorf("Claim() = (%s, attempt %d, lease %s), want the same job on a second attempt with a fresh lease",
			requeued.DocumentID, requeued.Attempt, requeued.LeaseToken)
	}
}

func TestFailFollowsTheRetryScheduleUntilTheAttemptsRunOut(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "retry-schedule@example.com")
	document := seedEligibleDocument(t, pool, userID, "retry-schedule.pdf")
	seedQueuedJob(t, repository, document)

	schedule := []struct {
		attempt        int
		wantDelay      time.Duration
		wantStatus     string
		wantProcessing string
	}{
		{attempt: 1, wantDelay: testOptions().FirstRetryDelay, wantStatus: "queued", wantProcessing: "pending"},
		{attempt: 2, wantDelay: testOptions().SecondRetryDelay, wantStatus: "queued", wantProcessing: "pending"},
		{attempt: 3, wantDelay: 0, wantStatus: "failed", wantProcessing: "failed"},
	}

	for step, want := range schedule {
		releaseJob(t, pool, storedJobKey(t, pool, document.ID))
		job, err := repository.Claim(ctx)
		if err != nil {
			t.Fatalf("Claim() on step %d error = %v", step+1, err)
		}
		if job.Attempt != want.attempt {
			t.Fatalf("Claim() attempt = %d, want %d", job.Attempt, want.attempt)
		}

		applied, err := repository.Fail(ctx, document.ID, job.LeaseToken, errors.New("the extractor failed"))
		if err != nil {
			t.Fatalf("Fail() on step %d error = %v", step+1, err)
		}
		if !applied {
			t.Fatalf("Fail() on step %d = false, want the guarded write to apply", step+1)
		}

		stored := storedJobOf(t, pool, document.ID)
		if stored.status != want.wantStatus {
			t.Errorf("job status after step %d = %q, want %q", step+1, stored.status, want.wantStatus)
		}
		if stored.leaseToken != nil || stored.leaseExpiresAt != nil {
			t.Errorf("job lease after step %d = (%v, %v), want it cleared", step+1, stored.leaseToken, stored.leaseExpiresAt)
		}
		if stored.lastError == nil {
			t.Errorf("job last error after step %d is empty, want the recorded failure", step+1)
		}
		if want.wantDelay == 0 {
			if stored.attempts != stored.maxAttempts {
				t.Errorf("job attempts = %d of %d, want the bound reached", stored.attempts, stored.maxAttempts)
			}
			continue
		}
		if remaining := remainingDelay(t, pool, document.ID, "available_at"); !withinTolerance(remaining, want.wantDelay) {
			t.Errorf("next attempt after step %d = %s from now, want %s from now", step+1, remaining, want.wantDelay)
		}
		if processing := documentProcessingStatus(t, pool, document.ID); processing != want.wantProcessing {
			t.Errorf("processing status after step %d = %q, want %q", step+1, processing, want.wantProcessing)
		}
	}

	if _, err := repository.Claim(ctx); !errors.Is(err, ErrNoEligibleJob) {
		t.Error("Claim() error = nil, want the exhausted job out of the queue")
	}
}

func TestFailPermanentlyFailsTheJobAndDocumentOnTheFirstAttempt(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "permanent-failure@example.com")
	document := seedEligibleDocument(t, pool, userID, "permanent-failure.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	cause := errors.New("the provider refused the model")
	applied, err := repository.FailPermanently(ctx, document.ID, job.LeaseToken, cause)
	if err != nil {
		t.Fatalf("FailPermanently() error = %v", err)
	}
	if !applied {
		t.Fatal("FailPermanently() = false, want the lease holder's write to apply")
	}

	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "failed" {
		t.Errorf("job status = %q, want failed on the first attempt", stored.status)
	}
	if stored.attempts != 1 || stored.maxAttempts != testOptions().MaxAttempts {
		t.Errorf("job attempts = %d of %d, want the consumed attempt kept without consuming the remaining retries",
			stored.attempts, stored.maxAttempts)
	}
	if stored.leaseToken != nil || stored.leaseExpiresAt != nil {
		t.Errorf("job lease = (%v, %v), want it cleared", stored.leaseToken, stored.leaseExpiresAt)
	}
	if stored.lastError == nil || *stored.lastError != cause.Error() {
		t.Errorf("job last error = %v, want the recorded failure", stored.lastError)
	}
	if processing := documentProcessingStatus(t, pool, document.ID); processing != "failed" {
		t.Errorf("processing status = %q, want failed", processing)
	}
	if _, err := repository.Claim(ctx); !errors.Is(err, ErrNoEligibleJob) {
		t.Error("Claim() error = nil, want the permanently failed job out of the queue")
	}
}

func TestFailPermanentlyRejectsAWorkerWithoutTheCurrentLease(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "permanent-stale@example.com")
	document := seedEligibleDocument(t, pool, userID, "permanent-stale.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	applied, err := repository.FailPermanently(ctx, document.ID, uuid.New(), errors.New("a stale worker reported a permanent failure"))
	if err != nil {
		t.Fatalf("FailPermanently() error = %v", err)
	}
	if applied {
		t.Error("FailPermanently() = true, want a stale lease to write nothing")
	}

	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "running" || stored.attempts != 1 {
		t.Errorf("stored job = (%q, attempt %d), want it left running with its attempt", stored.status, stored.attempts)
	}
	if stored.leaseToken == nil || *stored.leaseToken != job.LeaseToken {
		t.Errorf("stored lease = %v, want the token it was claimed with", stored.leaseToken)
	}
	if stored.leaseExpiresAt == nil {
		t.Error("stored lease expiration is empty, want the lease it was claimed with kept")
	}
	if stored.lastError != nil {
		t.Errorf("stored last error = %v, want none recorded for a rejected write", *stored.lastError)
	}
	if processing := documentProcessingStatus(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want it left pending", processing)
	}
}

func TestFailPermanentlyLeavesADocumentUnderDeletionUntouched(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "permanent-deleting@example.com")
	document := seedEligibleDocument(t, pool, userID, "permanent-deleting.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	markDeleting(t, pool, document.ID)

	applied, err := repository.FailPermanently(ctx, document.ID, job.LeaseToken, errors.New("the provider refused the model"))
	if err != nil {
		t.Fatalf("FailPermanently() error = %v", err)
	}
	if applied {
		t.Error("FailPermanently() = true, want a document under deletion to refuse the write")
	}
	if stored := storedJobOf(t, pool, document.ID); stored.status != "running" || stored.leaseToken == nil {
		t.Errorf("stored job = (%q, lease %v), want it left running under its lease", stored.status, stored.leaseToken)
	}
	if processing := documentProcessingStatus(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want the status columns of a deleting document untouched", processing)
	}
}

func TestFailPermanentlyRecordsNoCauseAsNull(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "permanent-no-cause@example.com")
	document := seedEligibleDocument(t, pool, userID, "permanent-no-cause.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	applied, err := repository.FailPermanently(ctx, document.ID, job.LeaseToken, nil)
	if err != nil {
		t.Fatalf("FailPermanently() error = %v", err)
	}
	if !applied {
		t.Fatal("FailPermanently() = false, want the lease holder's write to apply")
	}
	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "failed" || stored.lastError != nil {
		t.Errorf("stored job = (%q, last error %v), want failed with NULL as the cause", stored.status, stored.lastError)
	}
}

func TestFailRejectsAWorkerWithoutTheCurrentLease(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "stale-lease@example.com")
	document := seedEligibleDocument(t, pool, userID, "stale-lease.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	applied, err := repository.Fail(ctx, document.ID, uuid.New(), errors.New("a stale worker reported a failure"))
	if err != nil {
		t.Fatalf("Fail() error = %v", err)
	}
	if applied {
		t.Error("Fail() = true, want a stale lease to write nothing")
	}

	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "running" || stored.attempts != 1 {
		t.Errorf("stored job = (%q, attempt %d), want it left running with its attempt", stored.status, stored.attempts)
	}
	if stored.leaseToken == nil || *stored.leaseToken != job.LeaseToken {
		t.Errorf("stored lease = %v, want the token it was claimed with", stored.leaseToken)
	}
	if stored.leaseExpiresAt == nil {
		t.Error("stored lease expiration is empty, want the lease it was claimed with kept")
	}
	if stored.lastError != nil {
		t.Errorf("stored last error = %v, want none recorded for a rejected write", *stored.lastError)
	}
}

func TestFailRecordsNoCauseAsNull(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "no-cause@example.com")
	document := seedEligibleDocument(t, pool, userID, "no-cause.pdf")
	seedQueuedJob(t, repository, document)

	schedule := []struct {
		wantStatus string
		wantDelay  time.Duration
	}{
		{wantStatus: "queued", wantDelay: testOptions().FirstRetryDelay},
		{wantStatus: "queued", wantDelay: testOptions().SecondRetryDelay},
		{wantStatus: "failed", wantDelay: 0},
	}

	for step, want := range schedule {
		releaseJob(t, pool, storedJobKey(t, pool, document.ID))
		job, err := repository.Claim(ctx)
		if err != nil {
			t.Fatalf("Claim() on step %d error = %v", step+1, err)
		}

		applied, err := repository.Fail(ctx, document.ID, job.LeaseToken, nil)
		if err != nil {
			t.Fatalf("Fail() on step %d error = %v", step+1, err)
		}
		if !applied {
			t.Fatalf("Fail() on step %d = false, want the lease holder's write to apply", step+1)
		}

		stored := storedJobOf(t, pool, document.ID)
		if stored.status != want.wantStatus {
			t.Errorf("job status after step %d = %q, want %q", step+1, stored.status, want.wantStatus)
		}
		if stored.lastError != nil {
			t.Errorf("job last error after step %d = %q, want NULL without a cause", step+1, *stored.lastError)
		}
		if want.wantDelay == 0 {
			if stored.attempts != stored.maxAttempts {
				t.Errorf("job attempts = %d of %d, want the bound reached", stored.attempts, stored.maxAttempts)
			}
			continue
		}
		if remaining := remainingDelay(t, pool, document.ID, "available_at"); !withinTolerance(remaining, want.wantDelay) {
			t.Errorf("next attempt after step %d = %s from now, want %s from now", step+1, remaining, want.wantDelay)
		}
	}
}

func TestFailLeavesADocumentUnderDeletionUntouched(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "fail-deleting@example.com")
	document := seedEligibleDocument(t, pool, userID, "fail-deleting.pdf")
	seedQueuedJob(t, repository, document)
	job, err := repository.Claim(ctx)
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	markDeleting(t, pool, document.ID)

	applied, err := repository.Fail(ctx, document.ID, job.LeaseToken, errors.New("the extractor failed"))
	if err != nil {
		t.Fatalf("Fail() error = %v", err)
	}
	if applied {
		t.Error("Fail() = true, want a document under deletion to refuse the write")
	}
	if stored := storedJobOf(t, pool, document.ID); stored.status != "running" || stored.leaseToken == nil {
		t.Errorf("stored job = (%q, lease %v), want it left running under its lease", stored.status, stored.leaseToken)
	}
	if processing := documentProcessingStatus(t, pool, document.ID); processing != "pending" {
		t.Errorf("processing status = %q, want the status columns of a deleting document untouched", processing)
	}
}

func TestEnqueueRecordsOneQueuedJobPerDocument(t *testing.T) {
	pool := newJobTestPool(t)
	repository := newTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "enqueue@example.com")
	document := seedEligibleDocument(t, pool, userID, "enqueue.pdf")

	for attempt := 1; attempt <= 2; attempt++ {
		if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			return repository.Enqueue(ctx, tx, document.ID)
		}); err != nil {
			t.Fatalf("Enqueue() attempt %d error = %v", attempt, err)
		}
	}

	if rows := countJobs(t, pool, document.ID); rows != 1 {
		t.Errorf("job rows = %d, want exactly one for the document", rows)
	}
	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "queued" || stored.attempts != 0 || stored.lastError != nil {
		t.Errorf("stored job = (%q, attempt %d, error %v), want a fresh queued job", stored.status, stored.attempts, stored.lastError)
	}
}

func TestEnqueueWritesTheConfiguredAttemptBound(t *testing.T) {
	pool := newJobTestPool(t)
	ctx := context.Background()
	userID := seedUser(t, pool, "attempt-bound@example.com")
	document := seedEligibleDocument(t, pool, userID, "attempt-bound.pdf")

	repository, err := NewRepository(pool, Options{
		MaxAttempts:      5,
		LeaseDuration:    time.Minute,
		FirstRetryDelay:  time.Second,
		SecondRetryDelay: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return repository.Enqueue(ctx, tx, document.ID)
	}); err != nil {
		t.Fatalf("Enqueue() error = %v", err)
	}

	if stored := storedJobOf(t, pool, document.ID); stored.maxAttempts != 5 {
		t.Errorf("stored job attempt bound = %d, want the configured 5", stored.maxAttempts)
	}
}

func TestCompleteUploadEnqueuesInTheSameTransaction(t *testing.T) {
	pool := newJobTestPool(t)
	jobs := newTestRepository(t, pool)
	ctx := context.Background()

	documents, err := documents.NewRepository(pool)
	if err != nil {
		t.Fatalf("documents.NewRepository() error = %v", err)
	}
	userID := seedUser(t, pool, "settle@example.com")
	document := seedUploadingDocument(t, pool, userID, "settle.pdf")

	applied, err := documents.CompleteUpload(ctx, userID, document.ID, storedFileSizeBytes, storedDigest, func(ctx context.Context, tx pgx.Tx) error {
		return jobs.Enqueue(ctx, tx, document.ID)
	})
	if err != nil {
		t.Fatalf("CompleteUpload() error = %v", err)
	}
	if !applied {
		t.Fatal("CompleteUpload() = false, want the transition to apply")
	}

	if upload := documentUploadStatus(t, pool, document.ID); upload != "uploaded" {
		t.Errorf("upload status = %q, want uploaded", upload)
	}
	stored := storedJobOf(t, pool, document.ID)
	if stored.status != "queued" || stored.attempts != 0 {
		t.Errorf("stored job = (%q, attempt %d), want one queued job for the settled upload", stored.status, stored.attempts)
	}
	if job, err := jobs.Claim(ctx); err != nil || job.DocumentID != document.ID {
		t.Errorf("Claim() = (%+v, %v), want the enqueued job claimable", job, err)
	}
}

func TestAFailedEnqueueRollsTheUploadTransitionBack(t *testing.T) {
	pool := newJobTestPool(t)
	ctx := context.Background()

	documents, err := documents.NewRepository(pool)
	if err != nil {
		t.Fatalf("documents.NewRepository() error = %v", err)
	}
	userID := seedUser(t, pool, "failed-enqueue@example.com")
	document := seedUploadingDocument(t, pool, userID, "failed-enqueue.pdf")

	refused := errors.New("the job queue refused the insert")
	applied, err := documents.CompleteUpload(ctx, userID, document.ID, storedFileSizeBytes, storedDigest, func(context.Context, pgx.Tx) error {
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("CompleteUpload() error = %v, want the refused enqueue reported", err)
	}
	if applied {
		t.Error("CompleteUpload() = true, want the transition rolled back with the enqueue")
	}

	if upload := documentUploadStatus(t, pool, document.ID); upload != "uploading" {
		t.Errorf("upload status = %q, want the transition rolled back", upload)
	}
	if rows := countJobs(t, pool, document.ID); rows != 0 {
		t.Errorf("job rows = %d, want none after the rolled back transaction", rows)
	}
}

func newTestRepository(t *testing.T, pool *pgxpool.Pool) *Repository {
	t.Helper()

	repository, err := NewRepository(pool, testOptions())
	if err != nil {
		t.Fatalf("NewRepository() error = %v", err)
	}

	return repository
}

func newJobTestPool(t *testing.T) *pgxpool.Pool {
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

	name := "job_coordination_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create job coordination test database %s error = %v", name, err)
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
		dropJobTestDatabase(t, baseURL, name)
	})

	applyJobMigrations(t, pool)

	return pool
}

func dropJobTestDatabase(t *testing.T, baseURL, name string) {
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

func applyJobMigrations(t *testing.T, pool *pgxpool.Pool) {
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

type jobKey struct {
	id         uuid.UUID
	documentID uuid.UUID
	storageKey string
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

func seedEligibleDocument(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, filename string) *documents.Document {
	t.Helper()

	return seedJobDocument(t, pool, userID, filename, "uploaded", "active")
}

func seedUploadingDocument(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, filename string) *documents.Document {
	t.Helper()

	return seedJobDocument(t, pool, userID, filename, "uploading", "active")
}

func seedJobDocument(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, filename, uploadStatus, deletionStatus string) *documents.Document {
	t.Helper()

	documentID := uuid.New()
	storageKey := "users/" + userID.String() + "/" + documentID.String()
	const insertSQL = `INSERT INTO documents (id, user_id, original_filename, storage_key, mime_type, file_extension,
			file_size_bytes, sha256, upload_status, processing_status, deletion_status)
		VALUES ($1, $2, $3, $4, 'application/pdf', $5, $6, $7, $8, 'pending', $9)`
	if _, err := pool.Exec(
		context.Background(),
		insertSQL,
		documentID, userID, filename, storageKey, pdfExtension, storedFileSizeBytes,
		storedDigest, uploadStatus, deletionStatus,
	); err != nil {
		t.Fatalf("insert document error = %v", err)
	}

	return &documents.Document{
		ID:             documentID,
		UserID:         userID,
		StorageKey:     storageKey,
		FileExtension:  pdfExtension,
		UploadStatus:   uploadStatus,
		DeletionStatus: deletionStatus,
	}
}

func seedQueuedJob(t *testing.T, repository *Repository, document *documents.Document) jobKey {
	t.Helper()

	ctx := context.Background()
	if err := pgx.BeginTxFunc(ctx, repository.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		return repository.Enqueue(ctx, tx, document.ID)
	}); err != nil {
		t.Fatalf("enqueue the processing job of document %s error = %v", document.ID, err)
	}

	var key jobKey
	if err := repository.pool.QueryRow(
		ctx,
		`SELECT j.id, j.document_id, d.storage_key FROM processing_jobs j
			JOIN documents d ON d.id = j.document_id WHERE j.document_id = $1`,
		document.ID,
	).Scan(&key.id, &key.documentID, &key.storageKey); err != nil {
		t.Fatalf("read the stored processing job of document %s error = %v", document.ID, err)
	}

	return key
}

func storedJobKey(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) jobKey {
	t.Helper()

	var key jobKey
	if err := pool.QueryRow(
		context.Background(),
		`SELECT j.id, j.document_id, d.storage_key FROM processing_jobs j
			JOIN documents d ON d.id = j.document_id WHERE j.document_id = $1`,
		documentID,
	).Scan(&key.id, &key.documentID, &key.storageKey); err != nil {
		t.Fatalf("read the stored processing job of document %s error = %v", documentID, err)
	}

	return key
}

func releaseJob(t *testing.T, pool *pgxpool.Pool, key jobKey) {
	t.Helper()

	updateJobColumn(t, pool, key.documentID, "available_at = now()")
}

func ageJob(t *testing.T, pool *pgxpool.Pool, key jobKey) {
	t.Helper()

	updateJobColumn(t, pool, key.documentID, "available_at = now() - interval '5 minutes'")
}

func delayJob(t *testing.T, pool *pgxpool.Pool, key jobKey) {
	t.Helper()

	updateJobColumn(t, pool, key.documentID, "available_at = now() + interval '5 minutes'")
}

func exhaustJobRow(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	updateJobColumn(t, pool, documentID, "attempts = max_attempts")
}

func updateJobColumn(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID, assignment string) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"UPDATE processing_jobs SET "+assignment+" WHERE document_id = $1",
		documentID,
	); err != nil {
		t.Fatalf("update the processing job of document %s error = %v", documentID, err)
	}
}

func markDeleting(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		"UPDATE documents SET deletion_status = 'deleting' WHERE id = $1",
		documentID,
	); err != nil {
		t.Fatalf("mark document %s deleting error = %v", documentID, err)
	}
}

func holdJobLock(t *testing.T, pool *pgxpool.Pool, key jobKey) {
	t.Helper()

	ctx := context.Background()
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin locking transaction error = %v", err)
	}
	t.Cleanup(func() {
		if err := blocker.Rollback(context.Background()); err != nil {
			t.Errorf("release the locked job row error = %v", err)
		}
	})

	var locked int
	if err := blocker.QueryRow(ctx, "SELECT 1 FROM processing_jobs WHERE id = $1 FOR UPDATE", key.id).Scan(&locked); err != nil {
		t.Fatalf("lock the processing job row error = %v", err)
	}
}

type storedJob struct {
	status         string
	attempts       int
	maxAttempts    int
	leaseToken     *uuid.UUID
	leaseExpiresAt *time.Time
	lastError      *string
}

func storedJobOf(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) storedJob {
	t.Helper()

	var job storedJob
	if err := pool.QueryRow(
		context.Background(),
		"SELECT status, attempts, max_attempts, lease_token, lease_expires_at, last_error FROM processing_jobs WHERE document_id = $1",
		documentID,
	).Scan(&job.status, &job.attempts, &job.maxAttempts, &job.leaseToken, &job.leaseExpiresAt, &job.lastError); err != nil {
		t.Fatalf("read the processing job of document %s error = %v", documentID, err)
	}

	return job
}

func countJobs(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) int {
	t.Helper()

	var rows int
	if err := pool.QueryRow(
		context.Background(),
		"SELECT count(*) FROM processing_jobs WHERE document_id = $1",
		documentID,
	).Scan(&rows); err != nil {
		t.Fatalf("count the processing jobs of document %s error = %v", documentID, err)
	}

	return rows
}

func remainingDelay(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID, column string) time.Duration {
	t.Helper()

	switch column {
	case "available_at", "lease_expires_at":
	default:
		t.Fatalf("column %q is not a timestamp of a job", column)
	}

	var remaining time.Duration
	if err := pool.QueryRow(
		context.Background(),
		"SELECT "+column+" - now() FROM processing_jobs WHERE document_id = $1",
		documentID,
	).Scan(&remaining); err != nil {
		t.Fatalf("read the %s of document %s error = %v", column, documentID, err)
	}

	return remaining
}

func documentUploadStatus(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) string {
	t.Helper()

	var upload string
	if err := pool.QueryRow(
		context.Background(),
		"SELECT upload_status FROM documents WHERE id = $1",
		documentID,
	).Scan(&upload); err != nil {
		t.Fatalf("read the upload status of document %s error = %v", documentID, err)
	}

	return upload
}

func documentProcessingStatus(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) string {
	t.Helper()

	var processing string
	if err := pool.QueryRow(
		context.Background(),
		"SELECT processing_status FROM documents WHERE id = $1",
		documentID,
	).Scan(&processing); err != nil {
		t.Fatalf("read the processing status of document %s error = %v", documentID, err)
	}

	return processing
}

func withinTolerance(remaining, want time.Duration) bool {
	return remaining > want-claimTolerance && remaining < want+claimTolerance
}
