package http

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// loginTestEmail is the account the login endpoint tests sign in with.
const loginTestEmail = "login.session@example.com"

func TestLoginEndpointCreatesSession(t *testing.T) {
	engine, pool, _ := newLoginTestEngine(t)
	registerLoginUser(t, engine, loginTestEmail)

	recorder := serveLogin(engine, `{"email":"`+loginTestEmail+`","password":"`+registrationPassword+`"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d, want exactly the session cookie", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != "__Host-session" {
		t.Errorf("cookie name = %q, want %q", cookie.Name, "__Host-session")
	}
	if cookie.Path != "/" {
		t.Errorf("cookie path = %q, want %q", cookie.Path, "/")
	}
	if !cookie.Secure {
		t.Error("cookie Secure = false, want true")
	}
	if !cookie.HttpOnly {
		t.Error("cookie HttpOnly = false, want true")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie SameSite = %v, want %v", cookie.SameSite, http.SameSiteLaxMode)
	}
	// 30-day browser lifetime (2592000s) minus the elapsed request time.
	if cookie.MaxAge < 2591940 || cookie.MaxAge > 2592000 {
		t.Errorf("cookie Max-Age = %d, want about 2592000", cookie.MaxAge)
	}

	rawToken, signature, ok := strings.Cut(cookie.Value, ".")
	if !ok || rawToken == "" || signature == "" {
		t.Fatalf("cookie value = %q, want the raw.signature format", cookie.Value)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || len(decoded) != sha256.Size {
		t.Errorf("cookie signature = %q, want a base64 raw URL HMAC-SHA256", signature)
	}

	body := recorder.Body.String()
	var created struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	}
	decodeRegistrationResponse(t, recorder.Body, &created)
	if created.ID == "" {
		t.Error("id is empty")
	}
	if created.Email != loginTestEmail {
		t.Errorf("email = %q, want %q", created.Email, loginTestEmail)
	}
	for _, secret := range []string{registrationPassword, rawToken, cookie.Value, "token"} {
		if strings.Contains(body, secret) {
			t.Errorf("body = %q, must not contain %q", body, secret)
		}
	}

	// The persisted session carries only the SHA-256 hash of the raw token.
	var tokenHash string
	if err := pool.QueryRow(context.Background(), "SELECT token_hash FROM sessions").Scan(&tokenHash); err != nil {
		t.Fatalf("read token_hash error = %v", err)
	}
	sum := sha256.Sum256([]byte(rawToken))
	if tokenHash != hex.EncodeToString(sum[:]) {
		t.Errorf("token_hash = %q, want the SHA-256 hash of the raw token", tokenHash)
	}
	if tokenHash == cookie.Value {
		t.Error("token_hash equals the cookie value, want a hash")
	}
}

func TestLoginEndpointCookieAuthenticates(t *testing.T) {
	engine, _, authenticator := newLoginTestEngine(t)
	registerLoginUser(t, engine, loginTestEmail)

	recorder := serveLogin(engine, `{"email":"`+loginTestEmail+`","password":"`+registrationPassword+`"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}

	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d, want exactly the session cookie", len(cookies))
	}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(cookies[0])

	validated, err := authenticator.GetSession(request)
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if validated.User == nil {
		t.Fatal("GetSession() user = nil, want the registered user")
	}
	if validated.User.Email != loginTestEmail {
		t.Errorf("GetSession() user email = %q, want %q", validated.User.Email, loginTestEmail)
	}
}

func TestLoginEndpointRejectsBadCredentialsUniformly(t *testing.T) {
	engine, pool, _ := newLoginTestEngine(t)
	registerLoginUser(t, engine, loginTestEmail)

	wrongPassword := serveLogin(engine, `{"email":"`+loginTestEmail+`","password":"definitely not the password"}`)
	unknownEmail := serveLogin(engine, `{"email":"unknown.login@example.com","password":"`+registrationPassword+`"}`)

	for name, recorder := range map[string]*httptest.ResponseRecorder{
		"wrong password": wrongPassword,
		"unknown email":  unknownEmail,
	} {
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want %d, body = %s", name, recorder.Code, http.StatusUnauthorized, recorder.Body.String())
		}
		want := `{"error":"invalid credentials"}`
		if got := recorder.Body.String(); got != want {
			t.Errorf("%s: body = %q, want %q", name, got, want)
		}
		if setCookie := recorder.Header().Get("Set-Cookie"); setCookie != "" {
			t.Errorf("%s: Set-Cookie = %q, want none on failure", name, setCookie)
		}
	}
	if wrongPassword.Body.String() != unknownEmail.Body.String() {
		t.Errorf("failure bodies differ: %q vs %q", wrongPassword.Body.String(), unknownEmail.Body.String())
	}

	var sessions int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	if sessions != 0 {
		t.Errorf("sessions = %d, want 0 (failed logins must not create sessions)", sessions)
	}
}

func TestLoginEndpointRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "missing email", body: `{"password":"` + registrationPassword + `"}`},
		{name: "empty password", body: `{"email":"login@example.com","password":""}`},
		{name: "malformed email", body: `{"email":"not-an-email","password":"` + registrationPassword + `"}`},
		{name: "malformed body", body: `not-json`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, _, _ := newLoginTestEngine(t)

			recorder := serveLogin(engine, test.body)
			if recorder.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnprocessableEntity, recorder.Body.String())
			}
			if setCookie := recorder.Header().Get("Set-Cookie"); setCookie != "" {
				t.Errorf("Set-Cookie = %q, want none on failure", setCookie)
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

func TestLoginEndpointReturnsGeneric500(t *testing.T) {
	engine, _, authenticator := newLoginTestEngine(t)
	registerLoginUser(t, engine, loginTestEmail)

	// Closing the authenticator's database handle forces an unexpected
	// failure on the next login; the response must stay generic.
	if err := authenticator.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	recorder := serveLogin(engine, `{"email":"`+loginTestEmail+`","password":"`+registrationPassword+`"}`)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"login failed"}`; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	if setCookie := recorder.Header().Get("Set-Cookie"); setCookie != "" {
		t.Errorf("Set-Cookie = %q, want none on failure", setCookie)
	}
	for _, internal := range []string{"goroutine", "panic", "sql", "SELECT", "closed", "stack"} {
		if strings.Contains(recorder.Body.String(), internal) {
			t.Errorf("body = %q, must not contain %q", recorder.Body.String(), internal)
		}
	}
}

func TestLoginRouteRequiresAuthenticator(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error { return nil })

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/sessions",
		strings.NewReader(`{"email":"user@example.com","password":"`+registrationPassword+`"}`))
	request.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d without an authenticator", recorder.Code, http.StatusNotFound)
	}
}

// newLoginTestEngine returns an engine with the auth routes mounted, a pool to
// the migrated, truncated test database, and the authenticator the routes use
// (needed to validate issued session cookies).
func newLoginTestEngine(t *testing.T) (*gin.Engine, *pgxpool.Pool, *auth.Authenticator) {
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

	engine := newEngine(testConfig(t), testLogger(t), func(ctx context.Context) error { return nil }, authenticator)
	return engine, pool, authenticator
}

// registerLoginUser creates the account the login tests sign in with.
func registerLoginUser(t *testing.T, engine *gin.Engine, email string) {
	t.Helper()

	recorder := serveRegistration(engine, `{"email":"`+email+`","password":"`+registrationPassword+`"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("register status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}
}

// serveLogin posts a JSON body to POST /auth/sessions.
func serveLogin(engine *gin.Engine, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/sessions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, request)
	return recorder
}
