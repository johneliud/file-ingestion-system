package cleanup

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testOptions() Options {
	return Options{
		LeaseDuration: 2 * time.Minute,
		BackoffBase:   30 * time.Second,
		BackoffMax:    time.Hour,
	}
}

func TestNewRepositoryRejectsUnusableSettings(t *testing.T) {
	pool := &pgxpool.Pool{}

	tests := []struct {
		name    string
		options Options
	}{
		{
			name:    "no lease duration",
			options: Options{BackoffBase: time.Second, BackoffMax: time.Minute},
		},
		{
			name:    "no backoff base",
			options: Options{LeaseDuration: time.Minute, BackoffMax: time.Minute},
		},
		{
			name:    "no backoff maximum",
			options: Options{LeaseDuration: time.Minute, BackoffBase: time.Second},
		},
		{
			name:    "backoff maximum below the base",
			options: Options{LeaseDuration: time.Minute, BackoffBase: time.Minute, BackoffMax: time.Second},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repository, err := NewRepository(pool, test.options)
			if err == nil {
				t.Fatalf("NewRepository(%+v) error = nil, want the unusable settings rejected", test.options)
			}
			if repository != nil {
				t.Error("NewRepository() returned a repository, want none")
			}
		})
	}

	t.Run("no pool", func(t *testing.T) {
		repository, err := NewRepository(nil, testOptions())
		if err == nil {
			t.Fatal("NewRepository() without a pool error = nil, want a rejection")
		}
		if repository != nil {
			t.Error("NewRepository() returned a repository, want none")
		}
	})

	t.Run("valid settings", func(t *testing.T) {
		repository, err := NewRepository(pool, testOptions())
		if err != nil {
			t.Fatalf("NewRepository() error = %v", err)
		}
		if repository == nil {
			t.Fatal("NewRepository() returned nil, want a repository")
		}
	})
}

func TestBackoffDelayGrowsAndStaysBounded(t *testing.T) {
	const (
		base    = 30 * time.Second
		maximum = time.Hour
	)

	tests := []struct {
		attempt int
		wantMax time.Duration
	}{
		{attempt: 0, wantMax: base},
		{attempt: 1, wantMax: base},
		{attempt: 2, wantMax: 2 * base},
		{attempt: 3, wantMax: 4 * base},
		{attempt: 6, wantMax: 32 * base},
		{attempt: 7, wantMax: 64 * base},
		{attempt: 8, wantMax: maximum},
		{attempt: 100, wantMax: maximum},
	}

	for _, test := range tests {
		minDelay := backoffDelay(base, maximum, test.attempt, 0)
		maxDelay := backoffDelay(base, maximum, test.attempt, 1)
		if minDelay != test.wantMax/2 {
			t.Errorf("backoffDelay(attempt %d, jitter 0) = %s, want %s", test.attempt, minDelay, test.wantMax/2)
		}
		if maxDelay != test.wantMax {
			t.Errorf("backoffDelay(attempt %d, jitter 1) = %s, want %s", test.attempt, maxDelay, test.wantMax)
		}
		if minDelay > maxDelay {
			t.Errorf("backoffDelay(attempt %d) minimum %s exceeds maximum %s", test.attempt, minDelay, maxDelay)
		}
		if maxDelay > maximum {
			t.Errorf("backoffDelay(attempt %d) = %s, want it bounded by %s", test.attempt, maxDelay, maximum)
		}
	}

	for _, jitter := range []float64{-1, 2, 0.5, 0.9} {
		got := backoffDelay(base, maximum, 4, jitter)
		if got < base/2 || got > maximum {
			t.Errorf("backoffDelay(jitter %v) = %s, want it within [%s, %s]", jitter, got, base/2, maximum)
		}
	}
}

func TestBackoffDelayClampsJitter(t *testing.T) {
	if got, want := backoffDelay(30*time.Second, time.Hour, 1, -5), 15*time.Second; got != want {
		t.Errorf("backoffDelay() with negative jitter = %s, want %s", got, want)
	}
	if got, want := backoffDelay(30*time.Second, time.Hour, 1, 5), 30*time.Second; got != want {
		t.Errorf("backoffDelay() with jitter over one = %s, want %s", got, want)
	}
}

func TestClaimAndRecoveryRejectNonPositiveBounds(t *testing.T) {
	repository := &Repository{options: testOptions()}

	for _, limit := range []int{0, -1} {
		jobs, err := repository.Claim(context.Background(), limit)
		if err == nil {
			t.Errorf("Claim(%d) error = nil, want the bound rejected", limit)
		}
		if len(jobs) != 0 {
			t.Errorf("Claim(%d) = %v, want no job", limit, jobs)
		}
	}

	for _, batchSize := range []int{0, -1} {
		result, err := repository.RecoverExpired(context.Background(), batchSize)
		if err == nil {
			t.Errorf("RecoverExpired(%d) error = nil, want the bound rejected", batchSize)
		}
		if result.Requeued != 0 || len(result.Jobs) != 0 {
			t.Errorf("RecoverExpired(%d) = %+v, want no recovered job", batchSize, result)
		}
	}
}

func TestLeaseGuardsRejectIncompleteCalls(t *testing.T) {
	repository := &Repository{options: testOptions()}

	if _, err := repository.Renew(context.Background(), uuid.Nil, uuid.New()); err == nil {
		t.Error("Renew() without a job id error = nil, want a rejection")
	}
	if _, err := repository.Renew(context.Background(), uuid.New(), uuid.Nil); err == nil {
		t.Error("Renew() without a lease token error = nil, want a rejection")
	}
	if _, err := repository.Requeue(context.Background(), uuid.Nil, uuid.New(), nil); err == nil {
		t.Error("Requeue() without a job id error = nil, want a rejection")
	}
	if _, err := repository.Requeue(context.Background(), uuid.New(), uuid.Nil, nil); err == nil {
		t.Error("Requeue() without a lease token error = nil, want a rejection")
	}
	if _, err := repository.Complete(context.Background(), uuid.Nil, uuid.New(), uuid.New()); err == nil {
		t.Error("Complete() without a job id error = nil, want a rejection")
	}
	if _, err := repository.Complete(context.Background(), uuid.New(), uuid.Nil, uuid.New()); err == nil {
		t.Error("Complete() without a document id error = nil, want a rejection")
	}
	if _, err := repository.Complete(context.Background(), uuid.New(), uuid.New(), uuid.Nil); err == nil {
		t.Error("Complete() without a lease token error = nil, want a rejection")
	}
}

func TestRecordedErrorKeepsAMessageAndAnswersNoCause(t *testing.T) {
	cause := &testError{"object storage unavailable"}

	if got := recordedError(cause); got != cause.Error() {
		t.Errorf("recordedError() = %v, want the cause message", got)
	}
	if got := recordedError(nil); got != nil {
		t.Errorf("recordedError(nil) = %v, want a NULL marker", got)
	}
	if got := recordedError(&testError{"  "}); got != nil {
		t.Errorf("recordedError(blank) = %v, want a NULL marker", got)
	}
}

type testError struct {
	message string
}

func (e *testError) Error() string {
	return e.message
}
