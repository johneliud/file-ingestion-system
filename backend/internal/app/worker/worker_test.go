package worker

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	platformapp "github.com/johneliud/file-ingestion-system/backend/internal/app"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/database"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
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

// buildApplicationDependencies holds the logger and the lazily-connected pool a startup build runs over; no statement ever reaches the pool because a refused build fails before one does.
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

// startupWorkerConfig is the configuration a valid worker startup carries, with the summarization settings the case replaces.
func startupWorkerConfig() config.WorkerConfig {
	return config.WorkerConfig{
		Storage: config.StorageConfig{
			Endpoint:       "127.0.0.1:9000",
			AccessKey:      "minioadmin",
			SecretKey:      "minioadmin",
			Bucket:         "documents",
			MaxUploadBytes: 25 * 1024 * 1024,
		},
		Extraction: config.ExtractionConfig{
			Timeout:     30 * time.Second,
			MaxPDFBytes: 25 * 1024 * 1024,
			MaxPages:    1000,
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

	// The first pass reached the queue and got its answer, so the run loop is under way before the case shuts it down.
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
	// Every queued job settles before the cancellation, so the case cannot shut a job in flight down.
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

	// The wait returns only once a pass observed the claim failure, so the case never shuts the worker down before the failure happened.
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
	// A second pass finds the queue empty, because the settled job left it.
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

// application builds the application under test over the fakes, with a pool no statement ever reaches.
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

// waitForClaims waits until the queue answered the number of claims the case expects, so a wait cannot return before a pass received the answer a claim gave.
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

// waitForCompletions waits until the pipeline settled the number of jobs the case expects, so a wait cannot return while a job is still in flight.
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

// waitForClaimFailure waits until the queue answered a claim with the error the case configured, so a wait cannot return before a pass observed the claim failure.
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
