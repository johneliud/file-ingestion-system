package documents

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/google/uuid"
)

// fakeStore is an in-memory ObjectStorage that records what the recovery decision asked of it.
type fakeStore struct {
	objects     map[string]fakeObject
	existsError error
	deleteError error
	existsCalls []string
	deleteCalls []string
}

type fakeObject struct {
	contentType string
	data        []byte
}

func newFakeStore() *fakeStore {
	return &fakeStore{objects: make(map[string]fakeObject)}
}

// put stores an object so a test can arrange a stale upload that left bytes behind.
func (f *fakeStore) put(key string) {
	f.objects[key] = fakeObject{contentType: "application/pdf", data: []byte("%PDF-1.4 abandoned")}
}

func (f *fakeStore) Put(_ context.Context, key string, contentType string, _ int64, reader io.Reader) error {
	if reader == nil {
		return errors.New("fake store: reader is required")
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	f.objects[key] = fakeObject{contentType: contentType, data: data}

	return nil
}

func (f *fakeStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	object, ok := f.objects[key]
	if !ok {
		return nil, errors.New("fake store: object not found")
	}

	return io.NopCloser(bytes.NewReader(object.data)), nil
}

func (f *fakeStore) Delete(_ context.Context, key string) error {
	if f.deleteError != nil {
		return f.deleteError
	}
	f.deleteCalls = append(f.deleteCalls, key)
	delete(f.objects, key)

	return nil
}

func (f *fakeStore) Exists(_ context.Context, key string) (bool, error) {
	if f.existsError != nil {
		return false, f.existsError
	}
	f.existsCalls = append(f.existsCalls, key)

	_, ok := f.objects[key]

	return ok, nil
}

func TestAbandonStaleUploadRemovesAPresentObject(t *testing.T) {
	store := newFakeStore()
	upload := newTestStaleUpload()
	store.put(upload.storageKey)

	var markedFailed []uuid.UUID
	markFailed := func(_ context.Context, _, documentID uuid.UUID) (bool, error) {
		markedFailed = append(markedFailed, documentID)
		return true, nil
	}

	outcome, err := abandonStaleUpload(context.Background(), store, markFailed, upload)
	if err != nil {
		t.Fatalf("abandonStaleUpload() error = %v", err)
	}
	if !outcome.DeletedObject {
		t.Error("DeletedObject = false, want the present object reported as removed")
	}
	if !outcome.MarkedFailed {
		t.Error("MarkedFailed = false, want the row reported as failed")
	}
	if len(store.existsCalls) != 1 || store.existsCalls[0] != upload.storageKey {
		t.Errorf("Exists() calls = %v, want one call for %q", store.existsCalls, upload.storageKey)
	}
	if len(store.deleteCalls) != 1 || store.deleteCalls[0] != upload.storageKey {
		t.Errorf("Delete() calls = %v, want one call for %q", store.deleteCalls, upload.storageKey)
	}
	if len(markedFailed) != 1 || markedFailed[0] != upload.documentID {
		t.Errorf("transition calls = %v, want one call for %s", markedFailed, upload.documentID)
	}
	if _, ok := store.objects[upload.storageKey]; ok {
		t.Error("the object is still stored, want it deleted")
	}
}

func TestAbandonStaleUploadSkipsDeleteForAnAbsentObject(t *testing.T) {
	store := newFakeStore()
	upload := newTestStaleUpload()

	outcome, err := abandonStaleUpload(context.Background(), store, func(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
		return true, nil
	}, upload)
	if err != nil {
		t.Fatalf("abandonStaleUpload() error = %v", err)
	}
	if outcome.DeletedObject {
		t.Error("DeletedObject = true, want no object removed for an upload that left none behind")
	}
	if !outcome.MarkedFailed {
		t.Error("MarkedFailed = false, want the row reported as failed")
	}
	if len(store.deleteCalls) != 0 {
		t.Errorf("Delete() calls = %v, want none for an absent object", store.deleteCalls)
	}
}

func TestAbandonStaleUploadStopsWhenTheConfirmationFails(t *testing.T) {
	store := newFakeStore()
	upload := newTestStaleUpload()
	store.put(upload.storageKey)
	store.existsError = errors.New("fake store: confirmation failed")

	var markedFailed int
	markFailed := func(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
		markedFailed++
		return true, nil
	}

	if _, err := abandonStaleUpload(context.Background(), store, markFailed, upload); err == nil {
		t.Fatal("abandonStaleUpload() error = nil, want the confirmation failure reported")
	}
	if len(store.deleteCalls) != 0 {
		t.Errorf("Delete() calls = %v, want none after a failed confirmation", store.deleteCalls)
	}
	if markedFailed != 0 {
		t.Errorf("transition calls = %d, want none after a failed confirmation", markedFailed)
	}
}

func TestAbandonStaleUploadStopsWhenTheDeleteFails(t *testing.T) {
	store := newFakeStore()
	upload := newTestStaleUpload()
	store.put(upload.storageKey)
	store.deleteError = errors.New("fake store: delete failed")

	var markedFailed int
	markFailed := func(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
		markedFailed++
		return true, nil
	}

	if _, err := abandonStaleUpload(context.Background(), store, markFailed, upload); err == nil {
		t.Fatal("abandonStaleUpload() error = nil, want the delete failure reported")
	}
	if markedFailed != 0 {
		t.Errorf("transition calls = %d, want none while the object is still stored", markedFailed)
	}
}

func TestAbandonStaleUploadReportsAnotherConcurrentTransition(t *testing.T) {
	store := newFakeStore()
	upload := newTestStaleUpload()

	outcome, err := abandonStaleUpload(context.Background(), store, func(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
		return false, nil
	}, upload)
	if err != nil {
		t.Fatalf("abandonStaleUpload() error = %v", err)
	}
	if outcome.MarkedFailed {
		t.Error("MarkedFailed = true, want the guarded transition reported as not applied")
	}
}

func TestAbandonStaleUploadReportsATransitionFailure(t *testing.T) {
	store := newFakeStore()
	upload := newTestStaleUpload()

	if _, err := abandonStaleUpload(context.Background(), store, func(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
		return false, errors.New("fake store: transition failed")
	}, upload); err == nil {
		t.Fatal("abandonStaleUpload() error = nil, want the transition failure reported")
	}
}

// newTestStaleUpload builds a stale row the recovery decision can act on.
func newTestStaleUpload() staleUpload {
	userID := uuid.New()

	return staleUpload{
		documentID: uuid.New(),
		userID:     userID,
		storageKey: storageKey(userID, uuid.New()),
	}
}
