package database

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

const testConnectionString = "postgres://localhost/file_ingestion?sslmode=disable"

func TestNewPool(t *testing.T) {
	t.Run("requires connection URL", func(t *testing.T) {
		_, err := NewPool(context.Background(), config.DatabaseConfig{})
		assertErrorContains(t, err, "database connection URL is required")
	})

	t.Run("rejects invalid URL without exposing it", func(t *testing.T) {
		const secret = "super-secret-password"
		invalidURL := "postgres://user:" + secret + "@localhost/%zz"

		_, err := NewPool(context.Background(), config.DatabaseConfig{URL: invalidURL})
		assertErrorContains(t, err, "invalid URL")
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error exposed connection secret: %q", err)
		}
	})

	t.Run("creates and closes pool", func(t *testing.T) {
		pool, err := NewPool(context.Background(), config.DatabaseConfig{URL: testConnectionString})
		if err != nil {
			t.Fatalf("NewPool() error = %v", err)
		}
		if pool == nil {
			t.Fatal("NewPool() returned a nil pool")
		}

		pool.Close()
	})
}

func TestVerifyConnection(t *testing.T) {
	t.Run("rejects nil pool", func(t *testing.T) {
		err := VerifyConnection(context.Background(), nil)
		assertErrorContains(t, err, "pool is nil")
	})

	t.Run("propagates context cancellation", func(t *testing.T) {
		pool, err := NewPool(context.Background(), config.DatabaseConfig{URL: testConnectionString})
		if err != nil {
			t.Fatalf("NewPool() error = %v", err)
		}
		defer pool.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err = VerifyConnection(ctx, pool)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("VerifyConnection() error = %v, want context.Canceled", err)
		}
	})

	t.Run("reports failure for closed pool", func(t *testing.T) {
		pool, err := NewPool(context.Background(), config.DatabaseConfig{URL: testConnectionString})
		if err != nil {
			t.Fatalf("NewPool() error = %v", err)
		}
		pool.Close()

		err = VerifyConnection(context.Background(), pool)
		assertErrorContains(t, err, "connection failed")
	})
}

func TestPoolsAreIndependent(t *testing.T) {
	first, err := NewPool(context.Background(), config.DatabaseConfig{URL: testConnectionString})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	second, err := NewPool(context.Background(), config.DatabaseConfig{URL: testConnectionString})
	if err != nil {
		t.Fatalf("NewPool() error = %v", err)
	}
	defer second.Close()

	if first == second {
		t.Fatal("NewPool() returned the same pool instance")
	}

	first.Close()
}

func TestSafeConnectionError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "authentication failure", err: &pgconn.PgError{Code: "28P01"}, want: "authentication failed"},
		{name: "missing database", err: &pgconn.PgError{Code: "3D000"}, want: "database does not exist"},
		{name: "permission failure", err: &pgconn.PgError{Code: "42501"}, want: "permission denied"},
		{name: "server error", err: &pgconn.PgError{Code: "XX000"}, want: "SQLSTATE XX000"},
		{name: "DNS failure", err: &net.DNSError{Err: "not found"}, want: "database host could not be resolved"},
		{name: "TLS failure", err: &tls.CertificateVerificationError{Err: errors.New("invalid certificate")}, want: "TLS certificate verification failed"},
		{name: "refused connection", err: &net.OpError{Err: syscall.ECONNREFUSED}, want: "connection refused"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := safeConnectionError(tt.err)
			assertErrorContains(t, err, tt.want)
		})
	}

	t.Run("rejects invalid server SQLSTATE", func(t *testing.T) {
		err := safeConnectionError(&pgconn.PgError{Code: "X\nY"})
		assertErrorContains(t, err, "database server error")
		if strings.Contains(err.Error(), "\n") {
			t.Errorf("error contains untrusted SQLSTATE: %q", err)
		}
	})
}

func assertErrorContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want error containing %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want error containing %q", err, want)
	}
}
