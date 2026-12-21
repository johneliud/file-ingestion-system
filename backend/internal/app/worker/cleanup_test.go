package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/cleanup"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
)

var testCleanupJobID = uuid.MustParse("66666666-6666-6666-6666-666666666666")

func testCleanupJob() *cleanup.Job {
	return &cleanup.Job{
		ID:             testCleanupJobID,
		DocumentID:     testDocumentID,
		StorageKey:     "users/" + testUserID.String() + "/" + testDocumentID.String(),
		Attempt:        2,
		LeaseToken:     testLeaseToken,
		LeaseExpiresAt: time.Now().Add(2 * time.Minute),
	}
}

type fakeCleanupJobStore struct {
	mu              sync.Mutex
	order           *[]string
	renewApplied    bool
	renewErr        error
	completeApplied bool
	completeErr     error
	requeueApplied  bool
	requeueErr      error
	renewCalls      int
	completeCalls   []cleanupSettlement
	requeueCalls    []cleanupSettlement
}

type cleanupSettlement struct {
	jobID      uuid.UUID
	documentID uuid.UUID
	leaseToken uuid.UUID
	cause      error
}

func (f *fakeCleanupJobStore) Renew(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renewCalls++

	return f.renewApplied, f.renewErr
}

func (f *fakeCleanupJobStore) Complete(_ context.Context, jobID, documentID, leaseToken uuid.UUID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.order != nil {
		*f.order = append(*f.order, "complete")
	}
	f.completeCalls = append(f.completeCalls, cleanupSettlement{jobID: jobID, documentID: documentID, leaseToken: leaseToken})

	return f.completeApplied, f.completeErr
}

func (f *fakeCleanupJobStore) Requeue(_ context.Context, jobID, leaseToken uuid.UUID, cause error) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requeueCalls = append(f.requeueCalls, cleanupSettlement{jobID: jobID, leaseToken: leaseToken, cause: cause})

	return f.requeueApplied, f.requeueErr
}

func (f *fakeCleanupJobStore) renewCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.renewCalls
}

func (f *fakeCleanupJobStore) completions() []cleanupSettlement {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]cleanupSettlement(nil), f.completeCalls...)
}

func (f *fakeCleanupJobStore) requeues() []cleanupSettlement {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]cleanupSettlement(nil), f.requeueCalls...)
}

type fakeCleanupObjectStore struct {
	mu          sync.Mutex
	order       *[]string
	deleteCalls []string
	deleteErr   error
	block       chan struct{}
	started     chan struct{}
}

func (f *fakeCleanupObjectStore) Put(context.Context, string, string, int64, io.Reader) error {
	return errors.New("cleanup never writes an object")
}

func (f *fakeCleanupObjectStore) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("cleanup never reads an object")
}

func (f *fakeCleanupObjectStore) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	f.deleteCalls = append(f.deleteCalls, key)
	if f.order != nil {
		*f.order = append(*f.order, "delete_object")
	}
	started := f.started
	block := f.block
	f.mu.Unlock()

	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if block != nil {
		<-block
	}

	return f.deleteErr
}

func (f *fakeCleanupObjectStore) Exists(context.Context, string) (bool, error) {
	return false, errors.New("cleanup never asks whether an object exists")
}

func (f *fakeCleanupObjectStore) deletedKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleteCalls...)
}

func discardLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNewCleanupRunnerRejectsMissingCollaborators(t *testing.T) {
	if _, err := newCleanupRunner(nil, &fakeCleanupJobStore{}, &fakeCleanupObjectStore{}, time.Second); err == nil {
		t.Error("newCleanupRunner() without a logger error = nil, want a rejection")
	}
	if _, err := newCleanupRunner(discardLogger(t), nil, &fakeCleanupObjectStore{}, time.Second); err == nil {
		t.Error("newCleanupRunner() without a job store error = nil, want a rejection")
	}
	if _, err := newCleanupRunner(discardLogger(t), &fakeCleanupJobStore{}, nil, time.Second); err == nil {
		t.Error("newCleanupRunner() without an object store error = nil, want a rejection")
	}
	if _, err := newCleanupRunner(discardLogger(t), &fakeCleanupJobStore{}, &fakeCleanupObjectStore{}, 0); err == nil {
		t.Error("newCleanupRunner() without a renewal interval error = nil, want a rejection")
	}
}

func TestCleanupRunnerDeletesTheObjectBeforeItsDatabaseTransaction(t *testing.T) {
	order := []string{}
	store := &fakeCleanupObjectStore{order: &order}
	jobs := &fakeCleanupJobStore{order: &order, completeApplied: true, renewApplied: true}
	runner, err := newCleanupRunner(discardLogger(t), jobs, store, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newCleanupRunner() error = %v", err)
	}
	job := testCleanupJob()

	runner.run(context.Background(), job)

	if len(order) != 2 || order[0] != "delete_object" || order[1] != "complete" {
		t.Errorf("operation order = %v, want the object deleted before the database transaction", order)
	}
	if keys := store.deletedKeys(); len(keys) != 1 || keys[0] != job.StorageKey {
		t.Errorf("Delete() keys = %v, want [%q]", keys, job.StorageKey)
	}
	completions := jobs.completions()
	if len(completions) != 1 {
		t.Fatalf("Complete() calls = %d, want 1", len(completions))
	}
	if completions[0].jobID != job.ID || completions[0].documentID != job.DocumentID || completions[0].leaseToken != job.LeaseToken {
		t.Errorf("Complete() scope = %+v, want the claimed job and lease", completions[0])
	}
	if requeues := jobs.requeues(); len(requeues) != 0 {
		t.Errorf("Requeue() calls = %v, want none after success", requeues)
	}
}

func TestCleanupRunnerTreatsAnAbsentObjectAsDeleted(t *testing.T) {
	for _, deleteErr := range []error{nil, storage.ErrObjectNotFound} {
		store := &fakeCleanupObjectStore{deleteErr: deleteErr}
		jobs := &fakeCleanupJobStore{completeApplied: true, renewApplied: true}
		runner, err := newCleanupRunner(discardLogger(t), jobs, store, 5*time.Millisecond)
		if err != nil {
			t.Fatalf("newCleanupRunner() error = %v", err)
		}

		runner.run(context.Background(), testCleanupJob())

		if len(jobs.completions()) != 1 {
			t.Errorf("Complete() calls = %d for delete error %v, want the deletion completed", len(jobs.completions()), deleteErr)
		}
		if len(jobs.requeues()) != 0 {
			t.Errorf("Requeue() calls = %v for delete error %v, want none", jobs.requeues(), deleteErr)
		}
	}
}

func TestCleanupRunnerRequeuesWhenObjectDeletionFails(t *testing.T) {
	deleteErr := errors.New("object storage is unavailable")
	store := &fakeCleanupObjectStore{deleteErr: deleteErr}
	jobs := &fakeCleanupJobStore{completeApplied: true, requeueApplied: true, renewApplied: true}
	runner, err := newCleanupRunner(discardLogger(t), jobs, store, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newCleanupRunner() error = %v", err)
	}
	job := testCleanupJob()

	runner.run(context.Background(), job)

	if len(jobs.completions()) != 0 {
		t.Errorf("Complete() calls = %d, want none after an object deletion failure", len(jobs.completions()))
	}
	requeues := jobs.requeues()
	if len(requeues) != 1 {
		t.Fatalf("Requeue() calls = %d, want the failed attempt requeued", len(requeues))
	}
	if requeues[0].jobID != job.ID || requeues[0].leaseToken != job.LeaseToken {
		t.Errorf("Requeue() scope = %+v, want the claimed job and lease", requeues[0])
	}
	if !errors.Is(requeues[0].cause, deleteErr) {
		t.Errorf("Requeue() cause = %v, want the object deletion failure", requeues[0].cause)
	}
}

func TestCleanupRunnerRequeuesWhenTheDatabaseTransactionFails(t *testing.T) {
	databaseErr := errors.New("database connection lost")
	store := &fakeCleanupObjectStore{}
	jobs := &fakeCleanupJobStore{completeErr: databaseErr, requeueApplied: true, renewApplied: true}
	runner, err := newCleanupRunner(discardLogger(t), jobs, store, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newCleanupRunner() error = %v", err)
	}
	job := testCleanupJob()

	runner.run(context.Background(), job)

	requeues := jobs.requeues()
	if len(requeues) != 1 {
		t.Fatalf("Requeue() calls = %d, want the database failure requeued", len(requeues))
	}
	if !errors.Is(requeues[0].cause, databaseErr) {
		t.Errorf("Requeue() cause = %v, want the database failure", requeues[0].cause)
	}
}

func TestCleanupRunnerAbandonsAJobWhoseLeaseMovedOn(t *testing.T) {
	store := &fakeCleanupObjectStore{}
	jobs := &fakeCleanupJobStore{completeApplied: false, requeueApplied: true, renewApplied: true}
	runner, err := newCleanupRunner(discardLogger(t), jobs, store, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newCleanupRunner() error = %v", err)
	}

	runner.run(context.Background(), testCleanupJob())

	if len(jobs.completions()) != 1 {
		t.Errorf("Complete() calls = %d, want the stale holder fenced once", len(jobs.completions()))
	}
	if requeues := jobs.requeues(); len(requeues) != 0 {
		t.Errorf("Requeue() calls = %v, want the stale holder to change nothing", requeues)
	}
}

func TestCleanupRunnerAbandonsWhenRenewalLosesTheLease(t *testing.T) {
	started := make(chan struct{})
	store := &fakeCleanupObjectStore{started: started, block: make(chan struct{})}
	jobs := &fakeCleanupJobStore{renewApplied: false, completeApplied: true}
	runner, err := newCleanupRunner(discardLogger(t), jobs, store, time.Millisecond)
	if err != nil {
		t.Fatalf("newCleanupRunner() error = %v", err)
	}
	job := testCleanupJob()

	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.run(context.Background(), job)
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Delete() never started")
	}
	deadline := time.Now().Add(5 * time.Second)
	for jobs.renewCount() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("Renew() was never called, want the lease checked while the job runs")
		}
		time.Sleep(time.Millisecond)
	}
	close(store.block)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("run() did not return after the lease was lost")
	}

	if jobs.renewCount() < 1 {
		t.Error("Renew() was never called, want the lease checked while the job runs")
	}
	if len(jobs.completions()) != 0 {
		t.Errorf("Complete() calls = %d, want nothing committed after the lease was lost", len(jobs.completions()))
	}
	if requeues := jobs.requeues(); len(requeues) != 0 {
		t.Errorf("Requeue() calls = %v, want the lease-lost attempt left to recovery", requeues)
	}
}

func TestCleanupRunnerLogsOnlyTheCleanupJobFields(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	store := &fakeCleanupObjectStore{}
	jobs := &fakeCleanupJobStore{completeApplied: true, renewApplied: true}
	runner, err := newCleanupRunner(logger, jobs, store, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newCleanupRunner() error = %v", err)
	}
	job := testCleanupJob()

	runner.run(context.Background(), job)

	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &record); err != nil {
		t.Fatalf("decode log record error = %v, output = %q", err, output.String())
	}
	for _, key := range []string{"cleanup_job_id", "document_id", "attempt", "outcome", "duration_ms"} {
		if _, ok := record[key]; !ok {
			t.Errorf("log record is missing %q, got %v", key, record)
		}
	}
	if _, ok := record["error"]; ok {
		t.Errorf("log record carries an error field, want none")
	}
	if strings.Contains(output.String(), job.StorageKey) || strings.Contains(output.String(), "users/") {
		t.Errorf("log output = %q, must not carry the storage key", output.String())
	}
	if record["outcome"] != cleanupOutcomeCompleted {
		t.Errorf("log outcome = %v, want %q", record["outcome"], cleanupOutcomeCompleted)
	}
}

func TestCleanupErrorClassification(t *testing.T) {
	if !abandonedCleanup(errCleanupLeaseLost) {
		t.Error("abandonedCleanup(lease lost) = false, want true")
	}
	if !abandonedCleanup(context.Canceled) {
		t.Error("abandonedCleanup(context canceled) = false, want true")
	}
	if abandonedCleanup(errors.New("object storage failed")) {
		t.Error("abandonedCleanup(storage failure) = true, want a retryable failure")
	}
	if !isAbsentObject(nil) || !isAbsentObject(storage.ErrObjectNotFound) {
		t.Error("isAbsentObject() = false for a successful or absent deletion, want true")
	}
	if isAbsentObject(errors.New("permission denied")) {
		t.Error("isAbsentObject(other failure) = true, want false")
	}
}

type fakeCleanupQueue struct {
	mu           sync.Mutex
	claims       int
	batchSizes   []int
	claimJobs    func() ([]*cleanup.Job, error)
	result       cleanup.RecoveryResult
	recoverErr   error
	recovered    int
	recoverCalls chan struct{}
}

func (f *fakeCleanupQueue) Claim(ctx context.Context, limit int) ([]*cleanup.Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.claims++
	f.batchSizes = append(f.batchSizes, limit)
	claimJobs := f.claimJobs
	f.mu.Unlock()
	if claimJobs != nil {
		return claimJobs()
	}

	return nil, cleanup.ErrNoEligibleJob
}

func (f *fakeCleanupQueue) RecoverExpired(ctx context.Context, batchSize int) (cleanup.RecoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return cleanup.RecoveryResult{}, err
	}
	f.mu.Lock()
	f.recovered++
	recoverCalls := f.recoverCalls
	result := f.result
	err := f.recoverErr
	f.mu.Unlock()
	if recoverCalls != nil {
		select {
		case recoverCalls <- struct{}{}:
		default:
		}
	}

	return result, err
}

func (f *fakeCleanupQueue) claimCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.claims
}

func (f *fakeCleanupQueue) recoverCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.recovered
}

func TestRunSchedulesCleanupAndCleanupRecoveryLoopsAndStopsOnCancellation(t *testing.T) {
	f := newFixture(t)
	app := f.application(t, 1)
	queue := &fakeCleanupQueue{
		recoverCalls: make(chan struct{}, 64),
		result: cleanup.RecoveryResult{
			Requeued: 1,
			Jobs: []cleanup.RecoveredJob{{
				ID: testCleanupJobID, DocumentID: testCleanupJob().DocumentID, Attempt: 1, Outcome: cleanup.RecoveryOutcomeRequeued,
			}},
		},
	}
	jobStore := &fakeCleanupJobStore{completeApplied: true, renewApplied: true}
	store := &fakeCleanupObjectStore{}
	runner, err := newCleanupRunner(f.logger, jobStore, store, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newCleanupRunner() error = %v", err)
	}
	app.cleanup = queue
	app.cleanupRunner = runner
	app.cleanupPlan = cleanupSchedule{concurrency: 1, interval: 10 * time.Millisecond, batchSize: 7}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for queue.recoverCount() < 2 || queue.claimCount() < 1 {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the cleanup loop did not run on its schedule")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("application did not stop its cleanup loop after cancellation")
	}
}

func TestRunWaitsForInFlightCleanupBeforeItStops(t *testing.T) {
	f := newFixture(t)
	app := f.application(t, 1)
	started := make(chan struct{})
	block := make(chan struct{})
	store := &fakeCleanupObjectStore{started: started, block: block}
	jobStore := &fakeCleanupJobStore{completeApplied: true, renewApplied: true}
	runner, err := newCleanupRunner(f.logger, jobStore, store, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("newCleanupRunner() error = %v", err)
	}
	served := false
	queue := &fakeCleanupQueue{claimJobs: func() ([]*cleanup.Job, error) {
		if served {
			return nil, cleanup.ErrNoEligibleJob
		}
		served = true
		return []*cleanup.Job{testCleanupJob()}, nil
	}}
	app.cleanup = queue
	app.cleanupRunner = runner
	app.cleanupPlan = cleanupSchedule{concurrency: 1, interval: time.Hour, batchSize: 7}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("cleanup deletion never started")
	}
	cancel()

	select {
	case err := <-done:
		t.Fatalf("Run() = %v while cleanup was still in flight, want it to wait", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(block)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("application did not stop after the in-flight cleanup settled")
	}
	if claims := queue.claimCount(); claims != 1 {
		t.Errorf("Claim() calls = %d, want no claim after the first job and cancellation", claims)
	}
}
