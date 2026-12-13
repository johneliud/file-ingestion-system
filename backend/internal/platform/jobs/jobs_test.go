package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// testOptions carries the specification defaults, so the coordination the repository applies is the one production uses.
func testOptions() Options {
	return Options{
		MaxAttempts:      3,
		LeaseDuration:    2 * time.Minute,
		FirstRetryDelay:  30 * time.Second,
		SecondRetryDelay: 2 * time.Minute,
	}
}

func TestNewRepositoryRejectsWhatCannotClaimAJob(t *testing.T) {
	// An empty pool only has to be non-nil here, because the checks under test run before any statement does.
	pool := &pgxpool.Pool{}

	tests := []struct {
		name    string
		options Options
	}{
		{
			name:    "no attempt bound",
			options: Options{MaxAttempts: 0, LeaseDuration: time.Minute, FirstRetryDelay: time.Second, SecondRetryDelay: time.Second},
		},
		{
			name:    "no lease duration",
			options: Options{MaxAttempts: 3, FirstRetryDelay: time.Second, SecondRetryDelay: time.Second},
		},
		{
			name:    "no first retry delay",
			options: Options{MaxAttempts: 3, LeaseDuration: time.Minute, SecondRetryDelay: time.Second},
		},
		{
			name:    "no second retry delay",
			options: Options{MaxAttempts: 3, LeaseDuration: time.Minute, FirstRetryDelay: time.Second},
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
}

func TestRetryDelayFollowsTheAttemptThatFailed(t *testing.T) {
	repository := &Repository{options: Options{
		MaxAttempts:      3,
		LeaseDuration:    time.Minute,
		FirstRetryDelay:  7 * time.Second,
		SecondRetryDelay: 11 * time.Second,
	}}

	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{attempt: 1, want: 7 * time.Second},
		{attempt: 2, want: 11 * time.Second},
		// Only the two first delays are fixed by the specification, so every later attempt waits the second one.
		{attempt: 3, want: 11 * time.Second},
		{attempt: 4, want: 11 * time.Second},
	}
	for _, test := range tests {
		if got := repository.retryDelay(test.attempt); got != test.want {
			t.Errorf("retryDelay(%d) = %s, want %s", test.attempt, got, test.want)
		}
	}
}

func TestRecordedErrorKeepsAMessageAndAnswersNoCause(t *testing.T) {
	cause := errors.New("extract page 4: malformed document")

	if got := recordedError(cause); got != cause.Error() {
		t.Errorf("recordedError(%v) = %q, want the message of the cause", cause, got)
	}
	// A missing cause must reach the store as SQL NULL, so an empty string never reads as a recorded failure.
	if got := recordedError(nil); got != nil {
		t.Errorf("recordedError(nil) = %v, want a NULL marker", got)
	}
	if got := recordedError(errors.New("  \t ")); got != nil {
		t.Errorf("recordedError(a blank message) = %v, want a NULL marker", got)
	}
}

func TestValidateLeaseRejectsAnIncompleteCall(t *testing.T) {
	if err := validateLease(uuid.Nil, uuid.New()); err == nil {
		t.Error("validateLease() without a document id error = nil, want a rejection")
	}
	if err := validateLease(uuid.New(), uuid.Nil); err == nil {
		t.Error("validateLease() without a lease token error = nil, want a rejection")
	}
	if err := validateLease(uuid.New(), uuid.New()); err != nil {
		t.Errorf("validateLease() error = %v, want a complete call accepted", err)
	}
}

func TestRenewGuardsTheIdentifiersBeforeItQueries(t *testing.T) {
	// The empty pool field proves the guard answers before any statement is issued.
	repository := &Repository{options: Options{LeaseDuration: time.Minute}}

	if _, err := repository.Renew(context.Background(), uuid.Nil, uuid.New()); err == nil {
		t.Error("Renew() without a document id error = nil, want a rejection")
	}
	if _, err := repository.Renew(context.Background(), uuid.New(), uuid.Nil); err == nil {
		t.Error("Renew() without a lease token error = nil, want a rejection")
	}
}
