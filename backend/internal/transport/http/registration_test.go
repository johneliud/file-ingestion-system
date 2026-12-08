package http

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

const (
	// registrationMigrationsDir is the repository migrations directory,
	// relative to this package.
	registrationMigrationsDir = "../../../migrations"
	registrationTestSecret    = "0123456789abcdef0123456789abcdef"
	registrationPassword      = "correct horse battery staple"
)

func TestRegisterUserEndpointCreatesUser(t *testing.T) {
	engine, pool := newRegistrationTestEngine(t)

	recorder := serveRegistration(engine, `{"email":"  New.User@Example.com  ","password":"`+registrationPassword+`"}`)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	var created struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	}
	decodeRegistrationResponse(t, recorder.Body, &created)
	if created.ID == "" {
		t.Error("id is empty")
	}
	if created.Email != "new.user@example.com" {
		t.Errorf("email = %q, want %q", created.Email, "new.user@example.com")
	}

	var passwordHash string
	err := pool.QueryRow(context.Background(), "SELECT password_hash FROM users WHERE id = $1", created.ID).
		Scan(&passwordHash)
	if err != nil {
		t.Fatalf("read stored user error = %v", err)
	}
	if passwordHash == "" {
		t.Fatal("password_hash is empty")
	}
	if strings.Contains(passwordHash, registrationPassword) {
		t.Error("password_hash contains the raw password")
	}
	if !strings.Contains(passwordHash, "$argon2id$") {
		t.Errorf("password_hash = %q, want an Argon2id hash", passwordHash)
	}

	var sessions int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	if sessions != 0 {
		t.Errorf("sessions = %d, want 0 (registration must not issue a session)", sessions)
	}
}

func TestRegisterUserEndpointRejectsDuplicateEmail(t *testing.T) {
	engine, _ := newRegistrationTestEngine(t)

	first := serveRegistration(engine, `{"email":"duplicate@example.com","password":"`+registrationPassword+`"}`)
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want %d, body = %s", first.Code, http.StatusCreated, first.Body.String())
	}

	second := serveRegistration(engine, `{"email":"DUPlicate@Example.com","password":"`+registrationPassword+`"}`)
	if second.Code != http.StatusConflict {
		t.Fatalf("second status = %d, want %d, body = %s", second.Code, http.StatusConflict, second.Body.String())
	}
	if got := second.Body.String(); got != `{"error":"email already exists"}` {
		t.Errorf("body = %q, want %q", got, `{"error":"email already exists"}`)
	}
}

func TestRegisterUserEndpointRejectsInvalidInput(t *testing.T) {
	validPassword := registrationPassword
	overLongPassword := strings.Repeat("a", 129)

	tests := []struct {
		name string
		body string
	}{
		{name: "missing email", body: `{"password":"` + validPassword + `"}`},
		{name: "missing password", body: `{"email":"user@example.com"}`},
		{name: "empty fields", body: `{}`},
		{name: "malformed email", body: `{"email":"not-an-email","password":"` + validPassword + `"}`},
		{name: "short password", body: `{"email":"user@example.com","password":"` + strings.Repeat("a", 14) + `"}`},
		{name: "over-long password", body: `{"email":"user@example.com","password":"` + overLongPassword + `"}`},
		{name: "malformed body", body: `not-json`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, _ := newRegistrationTestEngine(t)

			recorder := serveRegistration(engine, test.body)
			if recorder.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnprocessableEntity, recorder.Body.String())
			}

			body := recorder.Body.String()
			var response map[string]any
			decodeRegistrationResponse(t, recorder.Body, &response)
			message, ok := response["error"].(string)
			if !ok || message == "" {
				t.Fatalf("body = %q, want a non-empty error message", body)
			}
			for _, internal := range []string{"goroutine", "panic", "SELECT", "stack", "limen"} {
				if strings.Contains(body, internal) {
					t.Errorf("body = %q, must not contain %q", body, internal)
				}
			}
		})
	}
}

func TestRegistrationRouteRequiresAuthenticator(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error { return nil })

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/users", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d without an authenticator", recorder.Code, http.StatusNotFound)
	}
}

// newRegistrationTestEngine returns an engine with the registration route
// mounted and a pool to the migrated, truncated test database.
func newRegistrationTestEngine(t *testing.T) (*gin.Engine, *pgxpool.Pool) {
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

	applyRegistrationMigrations(t, pool)

	if _, err := pool.Exec(context.Background(), "TRUNCATE users, sessions CASCADE"); err != nil {
		t.Fatalf("truncate tables error = %v", err)
	}

	authenticator, err := auth.New(config.AuthConfig{
		Secret:  registrationTestSecret,
		BaseURL: "http://localhost:8080",
	}, pool)
	if err != nil {
		t.Fatalf("auth.New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := authenticator.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	return newEngine(testConfig(t), testLogger(t), func(ctx context.Context) error { return nil }, authenticator), pool
}

// applyRegistrationMigrations applies the repository migrations to the test
// database using the pinned goose provider.
func applyRegistrationMigrations(t *testing.T, pool *pgxpool.Pool) {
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
		os.DirFS(registrationMigrationsDir),
		goose.WithLogger(goose.NopLogger()),
	)
	if err != nil {
		t.Fatalf("goose.NewProvider() error = %v", err)
	}
	if _, err := provider.Up(context.Background()); err != nil {
		t.Fatalf("apply migrations error = %v", err)
	}
}

// serveRegistration posts a JSON body to POST /auth/users.
func serveRegistration(engine *gin.Engine, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/users", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, request)
	return recorder
}

// decodeRegistrationResponse decodes a JSON response body.
func decodeRegistrationResponse(t *testing.T, body io.Reader, target any) {
	t.Helper()

	if err := json.NewDecoder(body).Decode(target); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
}
