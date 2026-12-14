package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/database"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/jobs"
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

func TestRunStopsAfterCancellation(t *testing.T) {
	f := newFixture(t)
	app := f.application(t, 1)
	pool := app.pool

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	waitForLog(t, f, "worker application started")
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
	f.jobs.claimErr = errors.New("the database refused the claim")
	app := f.application(t, 1)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx)
	}()

	waitForLog(t, f, "run one worker pass failed")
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

// waitForLog waits until the application logged the line the case expects.
func waitForLog(t *testing.T, f *fixture, line string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(f.logs.String(), line) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("logs never reported %q", line)
}

// waitForClaims waits until the queue handed out the number of jobs the case expects.
func waitForClaims(t *testing.T, f *fixture, want int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if f.jobs.claimCount() >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the queue claimed %d jobs, want at least %d", f.jobs.claimCount(), want)
}
