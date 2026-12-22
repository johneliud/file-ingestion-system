package documents

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestRequestDeletionGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	repository := &Repository{}

	if _, err := repository.RequestDeletion(context.Background(), uuid.Nil, uuid.New()); err == nil {
		t.Error("RequestDeletion() without a user id error = nil, want a rejection")
	}
	if _, err := repository.RequestDeletion(context.Background(), uuid.New(), uuid.Nil); err == nil {
		t.Error("RequestDeletion() without a document id error = nil, want a rejection")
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

func TestCompleteProcessingGuardsMissingIdentifiersBeforeItQueries(t *testing.T) {
	repository := &Repository{}

	if _, err := repository.CompleteProcessing(context.Background(), nil, uuid.Nil, uuid.New()); err == nil {
		t.Error("CompleteProcessing() without a user id error = nil, want a rejection")
	}
	if _, err := repository.CompleteProcessing(context.Background(), nil, uuid.New(), uuid.Nil); err == nil {
		t.Error("CompleteProcessing() without a document id error = nil, want a rejection")
	}
}

func TestListByUserGuardsMissingUserID(t *testing.T) {
	repository := &Repository{}

	if _, err := repository.ListByUser(context.Background(), uuid.Nil); err == nil {
		t.Error("ListByUser() without user id error = nil, want a rejection")
	}
}
