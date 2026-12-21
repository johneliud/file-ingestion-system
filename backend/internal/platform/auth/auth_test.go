package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/thecodearcher/limen"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

const (
	integrationMigrationsDir = "../../../migrations"

	testAuthSecret = "0123456789abcdef0123456789abcdef"
)

func TestNewRejectsNilPool(t *testing.T) {
	_, err := New(config.AuthConfig{Secret: testAuthSecret}, nil)
	if err == nil {
		t.Fatal("New() error = nil, want error")
	}
}

func TestNew(t *testing.T) {
	pool := newTestPool(t)
	authenticator, err := New(config.AuthConfig{
		Secret:  testAuthSecret,
		BaseURL: "http://localhost:8080",
	}, pool)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := authenticator.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	if authenticator.Limen == nil {
		t.Fatal("Limen = nil, want initialized instance")
	}
	if authenticator.config.Schema.GetIDColumnType() != limen.ColumnTypeUUID {
		t.Errorf("ID column type = %q, want %q", authenticator.config.Schema.GetIDColumnType(), limen.ColumnTypeUUID)
	}
}

func TestNewMapsSchema(t *testing.T) {
	pool := newTestPool(t)
	authenticator, err := New(config.AuthConfig{Secret: testAuthSecret}, pool)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := authenticator.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	schema := authenticator.config.Schema
	if schema.User.GetTableName() != "users" {
		t.Errorf("users table = %q, want %q", schema.User.GetTableName(), "users")
	}
	if got := schema.User.GetPasswordField(); got != "password_hash" {
		t.Errorf("users password column = %q, want %q", got, "password_hash")
	}
	if got := schema.User.GetEmailVerifiedAtField(); got != "email_verified_at" {
		t.Errorf("users email verified column = %q, want %q", got, "email_verified_at")
	}

	userColumns := columnNames(schema.User.Introspect(schema).GetColumns())
	for _, name := range []string{"first_name", "last_name"} {
		if _, ok := userColumns[name]; ok {
			t.Errorf("users schema includes %q, want name fields disabled", name)
		}
	}

	if schema.Session.GetTableName() != "sessions" {
		t.Errorf("sessions table = %q, want %q", schema.Session.GetTableName(), "sessions")
	}
	if got := schema.Session.GetTokenField(); got != "token_hash" {
		t.Errorf("sessions token column = %q, want %q", got, "token_hash")
	}
	if got := schema.Session.GetLastAccessField(); got != "last_seen_at" {
		t.Errorf("sessions last access column = %q, want %q", got, "last_seen_at")
	}
	if got := schema.Session.GetMetadataField(); got != "metadata" {
		t.Errorf("sessions metadata column = %q, want %q", got, "metadata")
	}
}

func TestUUIDGenerator(t *testing.T) {
	generator := uuidGenerator{}
	generated, err := generator.Generate(context.Background())
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	id, ok := generated.(string)
	if !ok {
		t.Fatalf("Generate() type = %T, want string", generated)
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		t.Fatalf("uuid.Parse(%q) error = %v", id, err)
	}
	if parsed.Version() != 4 {
		t.Errorf("uuid version = %d, want 4", parsed.Version())
	}
	if generator.GetColumnType() != limen.ColumnTypeUUID {
		t.Errorf("GetColumnType() = %q, want %q", generator.GetColumnType(), limen.ColumnTypeUUID)
	}
}

func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	pool, err := pgxpool.New(context.Background(), "postgres://localhost/file_ingestion_test?sslmode=disable")
	if err != nil {
		t.Fatalf("pgxpool.New() error = %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func columnNames(columns []limen.ColumnDefinition) map[string]struct{} {
	names := make(map[string]struct{}, len(columns))
	for _, column := range columns {
		names[string(column.LogicalField)] = struct{}{}
	}
	return names
}

func newIntegrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set: skipping PostgreSQL integration test")
	}

	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatalf("pgxpool.New() error = %v", err)
	}
	t.Cleanup(pool.Close)

	applyMigrations(t, pool)
	truncateTables(t, pool)
	return pool
}

func applyMigrations(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close migration database handle error = %v", err)
		}
	})

	provider, err := goose.NewProvider(
		goose.DialectPostgres,
		db,
		os.DirFS(integrationMigrationsDir),
		goose.WithLogger(goose.NopLogger()),
	)
	if err != nil {
		t.Fatalf("goose.NewProvider() error = %v", err)
	}
	if _, err := provider.Up(context.Background()); err != nil {
		t.Fatalf("apply migrations error = %v", err)
	}
}

func truncateTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	if _, err := pool.Exec(context.Background(), "TRUNCATE sessions, users CASCADE"); err != nil {
		t.Fatalf("truncate tables error = %v", err)
	}
}

func newIntegrationAuthenticator(t *testing.T, pool *pgxpool.Pool) *Authenticator {
	t.Helper()

	authenticator, err := New(config.AuthConfig{
		Secret:  testAuthSecret,
		BaseURL: "http://localhost:8080",
	}, pool)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := authenticator.Close(); err != nil {
			t.Errorf("close authenticator error = %v", err)
		}
	})
	return authenticator
}

func signedCookieValue(rawToken string, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(rawToken))
	return rawToken + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
