package storage

import (
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/minio/minio-go/v7"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// fakeConfig is a valid storage configuration used where the adapter must not reach the network.
func fakeConfig() config.StorageConfig {
	return config.StorageConfig{
		Endpoint:         "127.0.0.1:9000",
		AccessKey:        "access-key",
		SecretKey:        "secret-key",
		Bucket:           "documents",
		UseSSL:           false,
		MaxUploadBytes:   25 * 1024 * 1024,
		UploadStaleAfter: 0,
	}
}

func TestMinioStoreImplementsObjectStorage(t *testing.T) {
	// The assignment is the assertion: the package stops compiling when *MinioStore no longer implements the interface.
	var _ ObjectStorage = (*MinioStore)(nil)
}

func TestNewMinioStore(t *testing.T) {
	t.Run("accepts a complete configuration", func(t *testing.T) {
		store, err := NewMinioStore(fakeConfig())
		if err != nil {
			t.Fatalf("NewMinioStore() error = %v", err)
		}
		if store == nil {
			t.Fatal("NewMinioStore() returned a nil store")
		}
		if store.bucket != "documents" {
			t.Errorf("bucket = %q, want %q", store.bucket, "documents")
		}
		if store.maxUploadBytes != fakeConfig().MaxUploadBytes {
			t.Errorf("maxUploadBytes = %d, want %d", store.maxUploadBytes, fakeConfig().MaxUploadBytes)
		}
	})

	t.Run("rejects missing configuration", func(t *testing.T) {
		tests := []struct {
			name   string
			mutate func(*config.StorageConfig)
			want   string
		}{
			{name: "endpoint", mutate: func(c *config.StorageConfig) { c.Endpoint = "  " }, want: "storage endpoint is required"},
			{name: "access key", mutate: func(c *config.StorageConfig) { c.AccessKey = "" }, want: "storage access key is required"},
			{name: "secret key", mutate: func(c *config.StorageConfig) { c.SecretKey = "" }, want: "storage secret key is required"},
			{name: "bucket", mutate: func(c *config.StorageConfig) { c.Bucket = "" }, want: "storage bucket is required"},
			{name: "upload size", mutate: func(c *config.StorageConfig) { c.MaxUploadBytes = 0 }, want: "storage maximum upload size must be positive"},
			{name: "negative upload size", mutate: func(c *config.StorageConfig) { c.MaxUploadBytes = -1 }, want: "storage maximum upload size must be positive"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				cfg := fakeConfig()
				tt.mutate(&cfg)

				store, err := NewMinioStore(cfg)
				if err == nil {
					t.Fatalf("NewMinioStore() error = nil, want a rejection containing %q", tt.want)
				}
				if store != nil {
					t.Errorf("NewMinioStore() returned %v, want a nil store", store)
				}
				if !containsString(err.Error(), tt.want) {
					t.Errorf("NewMinioStore() error = %q, want it to contain %q", err, tt.want)
				}
			})
		}
	})

	t.Run("never leaks the secret key in an error", func(t *testing.T) {
		cfg := fakeConfig()
		cfg.MaxUploadBytes = 0

		_, err := NewMinioStore(cfg)
		if err == nil {
			t.Fatal("NewMinioStore() error = nil, want a rejection")
		}
		if containsString(err.Error(), cfg.SecretKey) || containsString(err.Error(), cfg.AccessKey) {
			t.Errorf("NewMinioStore() error = %q, want it free of credentials", err)
		}
	})
}

func TestMinioStorePutRejectsInputBeforeContactingTheStore(t *testing.T) {
	store, err := NewMinioStore(fakeConfig())
	if err != nil {
		t.Fatalf("NewMinioStore() error = %v", err)
	}

	ctx := context.Background()
	const key = "documents/user/file.pdf"
	const contentType = "application/pdf"

	if err := store.Put(ctx, "", contentType, 4, strings.NewReader("data")); err == nil {
		t.Error("Put() with an empty key error = nil, want a rejection")
	}
	if err := store.Put(ctx, key, contentType, 4, nil); err == nil {
		t.Error("Put() with a nil reader error = nil, want a rejection")
	}
	if err := store.Put(ctx, key, contentType, -2, strings.NewReader("data")); err == nil {
		t.Error("Put() with a negative size other than UnknownSize error = nil, want a rejection")
	}
}

func TestMinioStorePutRejectsAKnownOversizedObjectUpFront(t *testing.T) {
	store, err := NewMinioStore(fakeConfig())
	if err != nil {
		t.Fatalf("NewMinioStore() error = %v", err)
	}

	ctx := context.Background()
	const key = "documents/user/file.pdf"
	oversized := int64(store.maxUploadBytes + 1)

	err = store.Put(ctx, key, "application/pdf", oversized, strings.NewReader(strings.Repeat("x", 8)))
	if !errors.Is(err, ErrObjectTooLarge) {
		t.Fatalf("Put() error = %v, want ErrObjectTooLarge", err)
	}
	if !containsString(err.Error(), "exceeds the configured limit") {
		t.Errorf("Put() error = %q, want it to name the configured limit", err)
	}
}

func TestMinioStoreGetDeleteExistsRejectInvalidKeys(t *testing.T) {
	store, err := NewMinioStore(fakeConfig())
	if err != nil {
		t.Fatalf("NewMinioStore() error = %v", err)
	}

	ctx := context.Background()

	if _, err := store.Get(ctx, ""); err == nil {
		t.Error("Get() with an empty key error = nil, want a rejection")
	}
	if err := store.Delete(ctx, ""); err == nil {
		t.Error("Delete() with an empty key error = nil, want a rejection")
	}
	if _, err := store.Exists(ctx, ""); err == nil {
		t.Error("Exists() with an empty key error = nil, want a rejection")
	}
}

func TestUploadPartSize(t *testing.T) {
	tests := []struct {
		name           string
		maxUploadBytes int64
		want           int64
	}{
		{name: "below the protocol floor", maxUploadBytes: 1, want: minPartSize},
		{name: "at the protocol floor", maxUploadBytes: minPartSize, want: minPartSize},
		{name: "between the floor and the cap", maxUploadBytes: 8 * 1024 * 1024, want: 8 * 1024 * 1024},
		{name: "at the cap", maxUploadBytes: maxPartSize, want: maxPartSize},
		{name: "above the cap", maxUploadBytes: 64 * 1024 * 1024, want: maxPartSize},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := uploadPartSize(tt.maxUploadBytes); got != tt.want {
				t.Errorf("uploadPartSize(%d) = %d, want %d", tt.maxUploadBytes, got, tt.want)
			}
		})
	}
}

func TestIsObjectMissing(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "missing key", err: minio.ErrorResponse{Code: minio.NoSuchKey}, want: true},
		{name: "missing bucket", err: minio.ErrorResponse{Code: minio.NoSuchBucket}, want: false},
		{name: "other store error", err: minio.ErrorResponse{Code: "InternalError"}, want: false},
		{name: "unrelated error", err: errors.New("network is unreachable"), want: false},
		{name: "wrapped missing key", err: errors.Join(errors.New("context"), minio.ErrorResponse{Code: minio.NoSuchKey}), want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isObjectMissing(tt.err); got != tt.want {
				t.Errorf("isObjectMissing(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}

func TestValidateObjectKey(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want bool
	}{
		{name: "ordinary key", key: "documents/user/file.pdf", want: true},
		{name: "single segment", key: "file.pdf", want: true},
		{name: "empty", key: "", want: false},
		{name: "whitespace", key: "   ", want: false},
		{name: "too long", key: strings.Repeat("a", maxObjectKeyLength+1), want: false},
		{name: "at the length limit", key: strings.Repeat("a", maxObjectKeyLength), want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateObjectKey(tt.key)
			if tt.want && err != nil {
				t.Errorf("validateObjectKey(%q) error = %v, want it accepted", tt.key, err)
			}
			if !tt.want && err == nil {
				t.Errorf("validateObjectKey(%q) error = nil, want a rejection", tt.key)
			}
		})
	}
}

func TestLimitedReader(t *testing.T) {
	const limit = 32

	t.Run("returns the whole stream when it is exactly the limit", func(t *testing.T) {
		source := strings.NewReader(strings.Repeat("a", limit))

		got, err := io.ReadAll(newLimitedReader(source, limit))
		if err != nil {
			t.Fatalf("ReadAll() error = %v", err)
		}
		if len(got) != limit {
			t.Errorf("read %d bytes, want %d", len(got), limit)
		}
	})

	t.Run("returns the whole stream when it is shorter than the limit", func(t *testing.T) {
		got, err := io.ReadAll(newLimitedReader(strings.NewReader("short"), limit))
		if err != nil {
			t.Fatalf("ReadAll() error = %v", err)
		}
		if string(got) != "short" {
			t.Errorf("read %q, want %q", got, "short")
		}
	})

	t.Run("fails once the stream is one byte longer than the limit", func(t *testing.T) {
		reader := newLimitedReader(strings.NewReader(strings.Repeat("a", limit+1)), limit)

		got, err := io.ReadAll(reader)
		if !errors.Is(err, ErrObjectTooLarge) {
			t.Fatalf("ReadAll() error = %v, want ErrObjectTooLarge", err)
		}
		if len(got) != limit {
			t.Errorf("handed out %d bytes before failing, want %d", len(got), limit)
		}
	})

	t.Run("fails once the stream is much longer than the limit", func(t *testing.T) {
		reader := newLimitedReader(strings.NewReader(strings.Repeat("a", 10*limit)), limit)

		if _, err := io.ReadAll(reader); !errors.Is(err, ErrObjectTooLarge) {
			t.Fatalf("ReadAll() error = %v, want ErrObjectTooLarge", err)
		}
	})

	t.Run("counts bytes handed out across reads", func(t *testing.T) {
		reader := newLimitedReader(iotest.OneByteReader(strings.NewReader(strings.Repeat("a", limit+1))), limit)

		if _, err := io.ReadAll(reader); !errors.Is(err, ErrObjectTooLarge) {
			t.Fatalf("ReadAll() error = %v, want ErrObjectTooLarge", err)
		}
	})

	t.Run("propagates a read failure", func(t *testing.T) {
		failure := errors.New("read failed")
		reader := newLimitedReader(erroringReader{err: failure}, limit)

		if _, err := io.ReadAll(reader); !errors.Is(err, failure) {
			t.Fatalf("ReadAll() error = %v, want %v", err, failure)
		}
	})

	t.Run("survives a limit at the integer ceiling", func(t *testing.T) {
		reader := newLimitedReader(strings.NewReader("data"), math.MaxInt64)

		got, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("ReadAll() error = %v", err)
		}
		if string(got) != "data" {
			t.Errorf("read %q, want %q", got, "data")
		}
	})
}

// erroringReader fails every read.
type erroringReader struct {
	err error
}

func (e erroringReader) Read([]byte) (int, error) {
	return 0, e.err
}

func containsString(haystack, needle string) bool {
	return strings.Contains(haystack, needle)
}
