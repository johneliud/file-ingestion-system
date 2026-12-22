package worker

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	platformapp "github.com/johneliud/file-ingestion-system/backend/internal/app"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/database"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/documents"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/storage"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/summarization"
)

func TestNew(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := New(ctx, config.WorkerConfig{
		Shared: config.SharedConfig{
			Log: config.LogConfig{Level: "INFO", Format: "text"},
			Database: config.DatabaseConfig{
				URL: "postgres://localhost/file_ingestion_test?sslmode=disable",
			},
		},
	})
	if err == nil {
		t.Fatal("New() error = nil, want error")
	}
}

func buildApplicationDependencies(t *testing.T) *platformapp.Dependencies {
	t.Helper()

	pool, err := database.NewPool(context.Background(), config.DatabaseConfig{
		URL: "postgres://localhost/file_ingestion_test?sslmode=disable",
	})
	if err != nil {
		t.Fatalf("database.NewPool() error = %v", err)
	}
	t.Cleanup(pool.Close)

	logger, err := platformlogger.New(config.LogConfig{Level: "INFO", Format: "text"}, io.Discard)
	if err != nil {
		t.Fatalf("platformlogger.New() error = %v", err)
	}

	return &platformapp.Dependencies{Logger: logger, Pool: pool}
}

func startupWorkerConfig() config.WorkerConfig {
	return config.WorkerConfig{
		Storage: config.StorageConfig{
			Endpoint:         "127.0.0.1:9000",
			AccessKey:        "minioadmin",
			SecretKey:        "minioadmin",
			Bucket:           "documents",
			MaxUploadBytes:   25 * 1024 * 1024,
			UploadStaleAfter: 10 * time.Minute,
		},
		Extraction: config.ExtractionConfig{
			Timeout:     30 * time.Second,
			MaxPDFBytes: 25 * 1024 * 1024,
			MaxPages:    1000,
		},
		Cleanup: config.CleanupConfig{
			Concurrency:          1,
			LeaseDuration:        2 * time.Minute,
			LeaseRenewalInterval: 30 * time.Second,
			BackoffBase:          30 * time.Second,
			BackoffMax:           time.Hour,
			RecoveryInterval:     30 * time.Second,
			RecoveryBatchSize:    50,
		},
		Summarization: config.OpenRouterConfig{
			APIKey:          "test-openrouter-key",
			Model:           "test-model",
			BaseURL:         "https://openrouter.example/api/v1",
			Timeout:         time.Minute,
			MaxInputTokens:  100000,
			MaxOutputTokens: 2048,
		},
		Concurrency: 1,
		Shared: config.SharedConfig{
			Jobs: config.JobsConfig{
				MaxAttempts:          3,
				LeaseDuration:        2 * time.Minute,
				LeaseRenewalInterval: 30 * time.Second,
				FirstRetryDelay:      30 * time.Second,
				SecondRetryDelay:     2 * time.Minute,
				RecoveryInterval:     30 * time.Second,
				RecoveryBatchSize:    50,
			},
		},
	}
}

func TestBuildApplicationFailsWithoutValidSummarizationConfiguration(t *testing.T) {
	valid := startupWorkerConfig()
	missingKey := valid
	missingKey.Summarization.APIKey = ""
	blankModel := valid
	blankModel.Summarization.Model = "   "
	zeroTimeout := valid
	zeroTimeout.Summarization.Timeout = 0
	zeroInputTokens := valid
	zeroInputTokens.Summarization.MaxInputTokens = 0
	zeroOutputTokens := valid
	zeroOutputTokens.Summarization.MaxOutputTokens = 0
	relativeBaseURL := valid
	relativeBaseURL.Summarization.BaseURL = "openrouter.example/api/v1"

	cases := []struct {
		name string
		cfg  config.WorkerConfig
	}{
		{name: "missing api key", cfg: missingKey},
		{name: "blank model", cfg: blankModel},
		{name: "zero timeout", cfg: zeroTimeout},
		{name: "zero input tokens", cfg: zeroInputTokens},
		{name: "zero output tokens", cfg: zeroOutputTokens},
		{name: "relative base url", cfg: relativeBaseURL},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := buildApplication(buildApplicationDependencies(t), testCase.cfg)
			if err == nil {
				t.Fatalf("buildApplication() error = nil, want the summarization configuration refused")
			}
			if !summarization.IsPermanent(err) || summarization.IsRetryable(err) {
				t.Errorf("buildApplication() error = %v, want a permanent summarization failure", err)
			}
			if strings.Contains(err.Error(), valid.Summarization.APIKey) {
				t.Errorf("error = %q, must not carry the api key", err)
			}
		})
	}

	t.Run("builds over a valid configuration", func(t *testing.T) {
		application, err := buildApplication(buildApplicationDependencies(t), valid)
		if err != nil {
			t.Fatalf("buildApplication() error = %v, want the valid configuration accepted", err)
		}
		if application.pipeline == nil {
			t.Error("pipeline = nil, want the worker assembled over the summarization collaborators")
		}
	})
}

func TestRunStopsAfterCancellation(t *testing.T) {
	f := newFixture(t)
	app := f.application(t, 1)
	pool := app.pool

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	waitForClaims(t, f, 1)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("application did not stop after cancellation")
	}

	if err := database.VerifyConnection(context.Background(), pool); err == nil {
		t.Fatal("VerifyConnection() error = nil, want closed pool error")
	}
}

func TestRunProcessesEveryJobBeforeItStops(t *testing.T) {
	const queuedJobs = 3

	f := newFixture(t)
	f.jobs.claimsGranted = queuedJobs
	app := f.application(t, 2)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	waitForClaims(t, f, queuedJobs)
	waitForCompletions(t, f, queuedJobs)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("application did not stop after the jobs settled")
	}

	if granted := f.jobs.grantedCount(); granted != queuedJobs {
		t.Errorf("jobs handed out = %d, want every queued job handed out exactly once", granted)
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != queuedJobs {
		t.Errorf("Complete() calls = %d, want every claimed job settled", len(completions))
	}
}

func TestRunStopsClaimingOnceTheContextIsCancelled(t *testing.T) {
	f := newFixture(t)
	f.jobs.claimsGranted = 4
	app := f.application(t, 2)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := app.Run(ctx); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if claims := f.jobs.claimCount(); claims != 0 {
		t.Errorf("Claim() calls = %d, want no claim after a cancellation", claims)
	}
}

func TestRunKeepsWorkingAfterAClaimFailure(t *testing.T) {
	f := newFixture(t)
	f.jobs.claimsGranted = 1
	claimErr := errors.New("the database refused the claim")
	f.jobs.claimErr = claimErr
	app := f.application(t, 1)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	waitForClaimFailure(t, f, claimErr)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("application did not stop after a claim failure")
	}

	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 0 {
		t.Errorf("Complete() calls = %d, want no job settled while every claim fails", len(completions))
	}
}

func TestRunOnceReportsAnEmptyQueue(t *testing.T) {
	f := newFixture(t)
	app := f.application(t, 1)

	if err := app.RunOnce(context.Background()); !errors.Is(err, jobs.ErrNoEligibleJob) {
		t.Errorf("RunOnce() error = %v, want jobs.ErrNoEligibleJob", err)
	}
	if claims := f.jobs.claimCount(); claims != 1 {
		t.Errorf("Claim() calls = %d, want exactly one claim per pass", claims)
	}
}

func TestRunOnceRunsOneClaimedJobAndStopsThere(t *testing.T) {
	f := newFixture(t)
	f.jobs.claimsGranted = 1
	app := f.application(t, 1)

	if err := app.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if err := app.RunOnce(context.Background()); !errors.Is(err, jobs.ErrNoEligibleJob) {
		t.Errorf("RunOnce() second error = %v, want jobs.ErrNoEligibleJob", err)
	}
	if saves := f.contents.saved(); len(saves) != 1 {
		t.Errorf("Save() calls = %d, want exactly one result stored for the one pass", len(saves))
	}
	if completions := f.summarization.completions.recordedCompletions(); len(completions) != 1 {
		t.Errorf("Complete() calls = %d, want the one claimed job settled", len(completions))
	}
}

func TestRunOnceStopsBeforeAClaimWhenTheContextIsCancelled(t *testing.T) {
	f := newFixture(t)
	app := f.application(t, 1)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := app.RunOnce(ctx)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Errorf("RunOnce() error = %v, want the cancellation reported", err)
	}
	if claims := f.jobs.claimCount(); claims != 0 {
		t.Errorf("Claim() calls = %d, want no claim after a cancellation", claims)
	}
}

func (f *fixture) application(t *testing.T, concurrency int) *Application {
	t.Helper()

	pool, err := database.NewPool(context.Background(), config.DatabaseConfig{
		URL: "postgres://localhost/file_ingestion_test?sslmode=disable",
	})
	if err != nil {
		t.Fatalf("database.NewPool() error = %v", err)
	}
	t.Cleanup(pool.Close)

	return &Application{
		logger:      f.logger,
		pool:        pool,
		jobs:        f.jobs,
		pipeline:    f.pipeline,
		concurrency: concurrency,
	}
}

func waitForClaims(t *testing.T, f *fixture, want int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(f.jobs.answeredClaims()) >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the queue answered %d claims, want at least %d", len(f.jobs.answeredClaims()), want)
}

func waitForCompletions(t *testing.T, f *fixture, want int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(f.summarization.completions.recordedCompletions()) >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the pipeline settled %d jobs, want at least %d",
		len(f.summarization.completions.recordedCompletions()), want)
}

func TestRunSchedulesBothRecoveryLoopsAndStopsOnCancellation(t *testing.T) {
	f := newFixture(t)
	app := f.application(t, 1)
	jobRecovery := &fakeJobRecovery{
		callsForTest: make(chan struct{}, 64),
		result: jobs.RecoveryResult{
			Requeued: 1,
			Jobs: []jobs.RecoveredJob{{
				ID: testJobID, DocumentID: testDocumentID, Outcome: jobs.RecoveryOutcomeRequeued,
			}},
		},
	}
	uploadRecovery := &fakeUploadRecovery{
		callsForTest: make(chan struct{}, 64),
		result: documents.RecoveryResult{
			Failed: 1, RemovedObjects: 1, FailedDocumentIDs: []uuid.UUID{testDocumentID},
		},
	}
	app.jobRecovery = jobRecovery
	app.uploadRecovery = uploadRecovery
	app.store = f.store
	app.recovery = recoverySchedule{
		interval:   10 * time.Millisecond,
		batchSize:  7,
		staleAfter: 3 * time.Minute,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	waitForRecoveryCalls(t, jobRecovery.callsForTest, 2)
	waitForRecoveryCalls(t, uploadRecovery.callsForTest, 2)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("application did not stop its recovery loops after cancellation")
	}

	batchSizes := jobRecovery.recordedBatchSizes()
	if len(batchSizes) < 2 {
		t.Fatalf("RecoverExpired() calls = %d, want the scheduled loop to run repeatedly", len(batchSizes))
	}
	for _, batchSize := range batchSizes {
		if batchSize != 7 {
			t.Errorf("RecoverExpired() batch size = %d, want 7", batchSize)
		}
	}

	options := uploadRecovery.recordedOptions()
	if len(options) < 2 {
		t.Fatalf("RecoverStaleUploads() calls = %d, want the scheduled loop to run repeatedly", len(options))
	}
	for _, opts := range options {
		if opts.StaleAfter != 3*time.Minute || opts.BatchSize != 7 {
			t.Errorf("RecoverStaleUploads() options = %+v, want stale after 3m and batch size 7", opts)
		}
	}
	if stores := uploadRecovery.recordedStores(); len(stores) == 0 || stores[0] != f.store {
		t.Errorf("RecoverStaleUploads() store = %v, want the configured object store", stores)
	}
}

func TestRunKeepsRecoveringAfterARecoveryFailure(t *testing.T) {
	f := newFixture(t)
	app := f.application(t, 1)
	jobRecovery := &fakeJobRecovery{
		err:          errors.New("the database refused the recovery"),
		callsForTest: make(chan struct{}, 64),
	}
	app.jobRecovery = jobRecovery
	app.recovery = recoverySchedule{
		interval:  10 * time.Millisecond,
		batchSize: 7,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for jobRecovery.callCount() < 2 {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the recovery loop stopped after a failure, want it to retry on the schedule")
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
		t.Fatal("application did not stop after cancellation")
	}
}

type fakeJobRecovery struct {
	mu           sync.Mutex
	calls        int
	batchSizes   []int
	result       jobs.RecoveryResult
	err          error
	callsForTest chan struct{}
}

func (f *fakeJobRecovery) RecoverExpired(ctx context.Context, batchSize int) (jobs.RecoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return jobs.RecoveryResult{}, err
	}

	f.mu.Lock()
	f.calls++
	f.batchSizes = append(f.batchSizes, batchSize)
	f.mu.Unlock()

	select {
	case f.callsForTest <- struct{}{}:
	default:
	}

	return f.result, f.err
}

func (f *fakeJobRecovery) recordedBatchSizes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]int(nil), f.batchSizes...)
}

func (f *fakeJobRecovery) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls
}

type fakeUploadRecovery struct {
	mu           sync.Mutex
	calls        int
	stores       []storage.ObjectStorage
	options      []documents.RecoveryOptions
	result       documents.RecoveryResult
	err          error
	callsForTest chan struct{}
}

func (f *fakeUploadRecovery) RecoverStaleUploads(
	ctx context.Context,
	store storage.ObjectStorage,
	opts documents.RecoveryOptions,
) (documents.RecoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return documents.RecoveryResult{}, err
	}

	f.mu.Lock()
	f.calls++
	f.stores = append(f.stores, store)
	f.options = append(f.options, opts)
	f.mu.Unlock()

	select {
	case f.callsForTest <- struct{}{}:
	default:
	}

	return f.result, f.err
}

func (f *fakeUploadRecovery) recordedStores() []storage.ObjectStorage {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]storage.ObjectStorage(nil), f.stores...)
}

func (f *fakeUploadRecovery) recordedOptions() []documents.RecoveryOptions {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]documents.RecoveryOptions(nil), f.options...)
}

func waitForRecoveryCalls(t *testing.T, calls <-chan struct{}, want int) {
	t.Helper()

	for range want {
		select {
		case <-calls:
		case <-time.After(5 * time.Second):
			t.Fatal("the recovery loop did not run on its schedule")
		}
	}
}

func waitForClaimFailure(t *testing.T, f *fixture, cause error) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, err := range f.jobs.answeredClaims() {
			if errors.Is(err, cause) {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the queue answered %v, want a claim reporting %v", f.jobs.answeredClaims(), cause)
}
