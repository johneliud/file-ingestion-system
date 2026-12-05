package database

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// NewPool creates a PostgreSQL connection pool from the shared configuration.
func NewPool(ctx context.Context, cfg config.DatabaseConfig) (*pgxpool.Pool, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, errors.New("database connection URL is required")
	}

	poolConfig, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, errors.New("parse database connection configuration: invalid URL")
	}

	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("create database connection pool: %w", err)
	}

	return pool, nil
}

// VerifyConnection checks that the database is reachable and accepting queries.
func VerifyConnection(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("verify database connectivity: pool is nil")
	}

	if err := pool.Ping(ctx); err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			return fmt.Errorf("verify database connectivity: %w", err)
		case errors.Is(err, context.DeadlineExceeded):
			return fmt.Errorf("verify database connectivity: %w", err)
		default:
			return safeConnectionError(err)
		}
	}

	return nil
}

func safeConnectionError(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.Code {
		case "28P01", "28000":
			return errors.New("verify database connectivity: authentication failed")
		case "3D000":
			return errors.New("verify database connectivity: database does not exist")
		case "42501":
			return errors.New("verify database connectivity: permission denied")
		default:
			if isSQLState(pgErr.Code) {
				return fmt.Errorf("verify database connectivity: database server error (SQLSTATE %s)", pgErr.Code)
			}
			return errors.New("verify database connectivity: database server error")
		}
	}

	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return errors.New("verify database connectivity: database host could not be resolved")
	}

	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return errors.New("verify database connectivity: TLS certificate verification failed")
	}

	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("verify database connectivity: connection refused")
	case errors.Is(err, syscall.ECONNRESET):
		return errors.New("verify database connectivity: connection reset")
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return errors.New("verify database connectivity: connection timed out")
	}

	return errors.New("verify database connectivity: connection failed")
}

func isSQLState(code string) bool {
	if len(code) != 5 {
		return false
	}
	for _, character := range code {
		if (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}
