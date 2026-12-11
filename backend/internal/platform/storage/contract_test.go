package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// objectStorageContract runs the behaviour every ObjectStorage implementation must provide, against the fake in unit tests and against the real server in integration tests.
func objectStorageContract(t *testing.T, store ObjectStorage) {
	t.Helper()

	ctx := context.Background()
	const (
		key         = "contract/object.txt"
		contentType = "text/plain"
		content     = "the quick brown fox jumps over the lazy dog"
	)

	t.Run("puts and reads back an object of known size", func(t *testing.T) {
		if err := store.Put(ctx, key, contentType, int64(len(content)), strings.NewReader(content)); err != nil {
			t.Fatalf("Put() error = %v", err)
		}
		assertStoredObject(t, store, key, content)

		// Overwriting the same key replaces the object instead of failing.
		const replacement = "replacement content"
		if err := store.Put(ctx, key, contentType, int64(len(replacement)), strings.NewReader(replacement)); err != nil {
			t.Fatalf("Put() overwrite error = %v", err)
		}
		assertStoredObject(t, store, key, replacement)
	})

	t.Run("puts and reads back an object of unknown size", func(t *testing.T) {
		if err := store.Put(ctx, key, contentType, UnknownSize, strings.NewReader(content)); err != nil {
			t.Fatalf("Put() error = %v", err)
		}
		assertStoredObject(t, store, key, content)
	})

	t.Run("reputs an empty object of unknown size", func(t *testing.T) {
		emptyKey := key + ".empty"
		if err := store.Put(ctx, emptyKey, contentType, UnknownSize, strings.NewReader("")); err != nil {
			t.Fatalf("Put() error = %v", err)
		}
		assertStoredObject(t, store, emptyKey, "")
		if err := store.Delete(ctx, emptyKey); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}
	})

	t.Run("reports a missing object", func(t *testing.T) {
		reader, err := store.Get(ctx, "contract/never-stored.txt")
		if err != nil {
			t.Fatalf("Get() error = %v, want a reader that fails on read", err)
		}
		defer func() {
			if err := reader.Close(); err != nil {
				t.Errorf("reader.Close() error = %v", err)
			}
		}()

		if _, err := io.ReadAll(reader); !errors.Is(err, ErrObjectNotFound) {
			t.Errorf("ReadAll() error = %v, want ErrObjectNotFound", err)
		}

		exists, err := store.Exists(ctx, "contract/never-stored.txt")
		if err != nil {
			t.Fatalf("Exists() error = %v", err)
		}
		if exists {
			t.Error("Exists() = true for an object that was never stored")
		}
	})

	t.Run("reports existence", func(t *testing.T) {
		exists, err := store.Exists(ctx, key)
		if err != nil {
			t.Fatalf("Exists() error = %v", err)
		}
		if !exists {
			t.Error("Exists() = false for a stored object")
		}
	})

	t.Run("deletes an object", func(t *testing.T) {
		if err := store.Delete(ctx, key); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}

		exists, err := store.Exists(ctx, key)
		if err != nil {
			t.Fatalf("Exists() after delete error = %v", err)
		}
		if exists {
			t.Error("Exists() = true after the object was deleted")
		}
	})

	t.Run("deletes an absent object", func(t *testing.T) {
		// Idempotency: the object was deleted by the previous subtest, and a key
		// that was never stored must behave the same way.
		for _, absent := range []string{key, "contract/never-stored.txt"} {
			if err := store.Delete(ctx, absent); err != nil {
				t.Errorf("Delete(%q) error = %v, want idempotent success", absent, err)
			}
		}
	})

	t.Run("rejects invalid input", func(t *testing.T) {
		if err := store.Put(ctx, "", contentType, 1, strings.NewReader(content)); err == nil {
			t.Error("Put() with an empty key error = nil, want a rejection")
		}
		if err := store.Put(ctx, key, contentType, 1, nil); err == nil {
			t.Error("Put() with a nil reader error = nil, want a rejection")
		}
		if err := store.Put(ctx, key, contentType, -2, strings.NewReader(content)); err == nil {
			t.Error("Put() with a negative size other than UnknownSize error = nil, want a rejection")
		}
		if _, err := store.Get(ctx, ""); err == nil {
			t.Error("Get() with an empty key error = nil, want a rejection")
		}
		if err := store.Delete(ctx, ""); err == nil {
			t.Error("Delete() with an empty key error = nil, want a rejection")
		}
		if _, err := store.Exists(ctx, ""); err == nil {
			t.Error("Exists() with an empty key error = nil, want a rejection")
		}
	})
}

// assertStoredObject verifies the store holds exactly want under key and that reading it back yields those bytes.
func assertStoredObject(t *testing.T, store ObjectStorage, key string, want string) {
	t.Helper()

	ctx := context.Background()

	exists, err := store.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists() error = %v", err)
	}
	if !exists {
		t.Fatalf("Exists() = false, want the object stored under %q", key)
	}

	reader, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Errorf("reader.Close() error = %v", err)
		}
	}()

	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if !bytes.Equal(got, []byte(want)) {
		t.Errorf("stored object = %q, want %q", got, want)
	}
}
