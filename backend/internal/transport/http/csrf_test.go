package http

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
	platformlogger "github.com/johneliud/file-ingestion-system/backend/internal/platform/logger"
)

// testAuthBaseURL is the allowed Origin of a pre-session request, shared by the engine and the authenticator of the test engines.
const testAuthBaseURL = "http://localhost:8080"

func TestCSRFTokenEndpointIssuesTokenAfterLogin(t *testing.T) {
	engine, pool, _ := newLoginTestEngine(t)
	_, cookie := registerAndLogin(t, engine, "csrf.issue@example.com")

	recorder := serveCSRFToken(engine, cookie)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store")
	}

	body := recorder.Body.String()
	token := decodeCSRFToken(t, recorder)
	if token == "" {
		t.Fatal("csrf_token is empty, want a raw synchronizer token")
	}

	for _, secret := range []string{registrationPassword, rawCookieToken(cookie), cookie.Value} {
		if strings.Contains(body, secret) {
			t.Errorf("body = %q, must not contain %q", body, secret)
		}
	}
	if strings.Count(body, token) != 1 {
		t.Errorf("body = %q, want the raw token exactly once", body)
	}

	// Only the SHA-256 hash of the issued token is persisted.
	var storedHash string
	err := pool.QueryRow(context.Background(),
		"SELECT csrf_token_hash FROM sessions WHERE token_hash = $1", sessionTokenHash(rawCookieToken(cookie))).
		Scan(&storedHash)
	if err != nil {
		t.Fatalf("read csrf_token_hash error = %v", err)
	}
	if storedHash != sessionTokenHash(token) {
		t.Errorf("csrf_token_hash = %q, want the hash of the issued token", storedHash)
	}
	if strings.Contains(storedHash, token) {
		t.Errorf("csrf_token_hash = %q, must not contain the raw token", storedHash)
	}
}

func TestCSRFTokenEndpointRequiresASession(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)

	tests := []struct {
		name   string
		cookie *http.Cookie
	}{
		{name: "no cookie", cookie: nil},
		{name: "garbage cookie value", cookie: &http.Cookie{Name: "__Host-session", Value: "not-a-session"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := serveCSRFToken(engine, test.cookie)
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnauthorized, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"authentication required"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
		})
	}
}

func TestCSRFTokenEndpointRejectsARevokedSession(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	_, cookie := registerAndLogin(t, engine, "csrf.revoked@example.com")
	token := csrfToken(t, engine, cookie)

	if recorder := serveLogoutWithToken(engine, cookie, token); recorder.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}

	recorder := serveCSRFToken(engine, cookie)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnauthorized, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"authentication required"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestStateChangingRequestRequiresTheCSRFToken(t *testing.T) {
	tests := []struct {
		name  string
		token func(*testing.T, *gin.Engine, *http.Cookie) string
	}{
		{name: "missing token", token: func(*testing.T, *gin.Engine, *http.Cookie) string { return "" }},
		{name: "invalid token", token: func(*testing.T, *gin.Engine, *http.Cookie) string { return "not-the-issued-token" }},
		{
			name: "token of another session",
			token: func(t *testing.T, engine *gin.Engine, _ *http.Cookie) string {
				_, other := registerAndLogin(t, engine, "csrf.other.session@example.com")
				return csrfToken(t, engine, other)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, _, _ := newLoginTestEngine(t)
			_, cookie := registerAndLogin(t, engine, "csrf.enforce@example.com")

			recorder := serveLogoutWithToken(engine, cookie, test.token(t, engine, cookie))
			if recorder.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusForbidden, recorder.Body.String())
			}
			assertGenericRejection(t, recorder)

			// A rejected state-changing request must not consume the session.
			if current := serveCurrentUser(engine, cookie); current.Code != http.StatusOK {
				t.Errorf("current user status = %d, want %d after a rejected request, body = %s",
					current.Code, http.StatusOK, current.Body.String())
			}
		})
	}
}

func TestStateChangingRequestAcceptsTheValidCSRFToken(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	_, cookie := registerAndLogin(t, engine, "csrf.accept@example.com")
	token := csrfToken(t, engine, cookie)

	recorder := serveLogoutWithToken(engine, cookie, token)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}
	if current := serveCurrentUser(engine, cookie); current.Code != http.StatusUnauthorized {
		t.Errorf("current user status = %d, want %d after the accepted logout, body = %s",
			current.Code, http.StatusUnauthorized, current.Body.String())
	}
}

func TestStateChangingRequestWithoutASessionStaysUnaffected(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)

	// Logout is idempotent for a client with no session at all, so the CSRF guard must not turn it into a rejection.
	recorder := serveLogout(engine, nil)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}
}

func TestCSRFTokenReissueInvalidatesThePreviousToken(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	_, cookie := registerAndLogin(t, engine, "csrf.rotate@example.com")
	first := csrfToken(t, engine, cookie)
	second := csrfToken(t, engine, cookie)

	if first == second {
		t.Fatal("reissue returned the same token, want a new one")
	}

	recorder := serveLogoutWithToken(engine, cookie, first)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d for the replaced token, body = %s", recorder.Code, http.StatusForbidden, recorder.Body.String())
	}
	assertGenericRejection(t, recorder)

	recorder = serveLogoutWithToken(engine, cookie, second)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d for the reissued token, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}
}

func TestPreSessionOriginGuard(t *testing.T) {
	tests := []struct {
		name   string
		origin string
		want   int
	}{
		{name: "allowed origin", origin: testAuthBaseURL, want: http.StatusCreated},
		// A non-browser client sends no Origin header and must not be rejected for that alone.
		{name: "absent origin", origin: "", want: http.StatusCreated},
		{name: "disallowed origin", origin: "http://evil.example", want: http.StatusForbidden},
		{name: "disallowed scheme", origin: "https://localhost:8080", want: http.StatusForbidden},
	}

	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			email := "csrf.origin." + strconv.Itoa(index) + "@example.com"
			engine, pool, _ := newLoginTestEngine(t)

			recorder := serveRegistrationWithOrigin(engine, `{"email":"`+email+`","password":"`+registrationPassword+`"}`, test.origin)
			if recorder.Code != test.want {
				t.Fatalf("registration status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}

			login := serveLoginWithOrigin(engine, `{"email":"`+email+`","password":"`+registrationPassword+`"}`, test.origin)
			if login.Code != test.want {
				t.Fatalf("login status = %d, want %d, body = %s", login.Code, test.want, login.Body.String())
			}

			if test.want == http.StatusForbidden {
				assertGenericRejection(t, recorder)
				assertGenericRejection(t, login)
			}

			var users, sessions int
			if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM users").Scan(&users); err != nil {
				t.Fatalf("count users error = %v", err)
			}
			if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
				t.Fatalf("count sessions error = %v", err)
			}
			wantUsers, wantSessions := 1, 1
			if test.want == http.StatusForbidden {
				wantUsers, wantSessions = 0, 0
			}
			if users != wantUsers {
				t.Errorf("users = %d, want %d (a rejected pre-session request must not change state)", users, wantUsers)
			}
			if sessions != wantSessions {
				t.Errorf("sessions = %d, want %d (a rejected pre-session request must not change state)", sessions, wantSessions)
			}
		})
	}
}

func TestRejectionBodiesDoNotDiscloseTheFailedCheck(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	_, cookie := registerAndLogin(t, engine, "csrf.generic@example.com")
	token := csrfToken(t, engine, cookie)

	missingToken := serveLogoutWithToken(engine, cookie, "")
	invalidToken := serveLogoutWithToken(engine, cookie, "not-the-issued-token")
	disallowedOrigin := serveRegistrationWithOrigin(engine, `{"email":"csrf.generic2@example.com","password":"`+registrationPassword+`"}`, "http://evil.example")

	for name, recorder := range map[string]*httptest.ResponseRecorder{
		"missing token":     missingToken,
		"invalid token":     invalidToken,
		"disallowed origin": disallowedOrigin,
	} {
		if recorder.Code != http.StatusForbidden {
			t.Errorf("%s: status = %d, want %d", name, recorder.Code, http.StatusForbidden)
		}
		if got, want := recorder.Body.String(), `{"error":"request rejected"}`; got != want {
			t.Errorf("%s: body = %s, want %s", name, got, want)
		}
		for _, internal := range []string{"csrf", "token", "origin", "session", "expired", "revoked", "cookie", "limen", "sql"} {
			if strings.Contains(recorder.Body.String(), internal) {
				t.Errorf("%s: body = %s, must not contain %q", name, recorder.Body.String(), internal)
			}
		}
		if recorder.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s: Set-Cookie = %q, want none on a rejected request", name, recorder.Header().Get("Set-Cookie"))
		}
	}

	// The valid token still works after the rejections.
	if recorder := serveLogoutWithToken(engine, cookie, token); recorder.Code != http.StatusNoContent {
		t.Errorf("status = %d, want %d for the valid token, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}
}

func TestSafeMethodsAreUnaffectedByTheCSRFGuard(t *testing.T) {
	engine, _, authenticator := newLoginTestEngine(t)
	_, cookie := registerAndLogin(t, engine, "csrf.safe.method@example.com")

	reached := false
	record := func(c *gin.Context) {
		reached = true
		c.Status(http.StatusOK)
	}
	probed := engine.Group("", apiVersion(), requireCSRFToken(testLogger(t), authenticator))
	probed.GET("/probe", record)
	probed.HEAD("/probe", record)
	probed.OPTIONS("/probe", record)
	probed.POST("/probe", record)

	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		reached = false
		request := apiRouteRequest(method, "/probe", "")
		request.AddCookie(cookie)
		request.Header.Set(apiVersionHeader, supportedAPIVersion)

		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Errorf("%s status = %d, want %d without a token, body = %s", method, recorder.Code, http.StatusOK, recorder.Body.String())
		}
		if !reached {
			t.Errorf("%s handler was not reached", method)
		}
	}

	// The same route under a state-changing method requires the token, sent under any header casing.
	token := csrfToken(t, engine, cookie)
	request := apiRouteRequest(http.MethodPost, "/probe", "")
	request.AddCookie(cookie)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set(strings.ToLower(csrfTokenHeader), token)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Errorf("status = %d, want %d with a valid token, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
}

// TestCSRFTokenValidationStoreFailureIsLogged covers a session-store failure: the answer stays generic while the log line names it.
func TestCSRFTokenValidationStoreFailureIsLogged(t *testing.T) {
	var output bytes.Buffer
	logger := captureLogger(t, &output)
	engine, pool, authenticator := newLoginTestEngineWithLogger(t, logger)
	_, cookie := registerAndLogin(t, engine, "csrf.store.failure@example.com")
	token := csrfToken(t, engine, cookie)

	// requireAuth establishes the session first, so only the token lookup that follows reaches the store.
	probed := engine.Group("", apiVersion(),
		requireAuth(authenticator),
		breakSessionStore(authenticator),
		requireCSRFToken(logger, authenticator),
	)
	probed.POST("/probe", func(c *gin.Context) { c.Status(http.StatusOK) })

	request := apiRouteRequest(http.MethodPost, "/probe", "")
	request.AddCookie(cookie)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set(csrfTokenHeader, token)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusForbidden, recorder.Body.String())
	}
	assertGenericRejection(t, recorder)

	logs := output.String()
	if !strings.Contains(logs, "csrf token validation failed") {
		t.Errorf("log = %q, want the store failure to be logged", logs)
	}
	assertNoLoggedSecret(t, logs, []string{token, rawCookieToken(cookie), cookie.Value, sessionIDOf(t, pool, cookie), registrationTestSecret})
}

// TestCSRFTokenMismatchIsNotLogged covers a rejected token, which must leave no log line behind.
func TestCSRFTokenMismatchIsNotLogged(t *testing.T) {
	var output bytes.Buffer
	engine, _, _ := newLoginTestEngineWithLogger(t, captureLogger(t, &output))
	_, cookie := registerAndLogin(t, engine, "csrf.mismatch@example.com")

	recorder := serveLogoutWithToken(engine, cookie, "not-the-issued-token")
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusForbidden, recorder.Body.String())
	}
	assertGenericRejection(t, recorder)

	if logs := output.String(); logs != "" {
		t.Errorf("log = %q, want no log line for a token mismatch", logs)
	}
}

// TestCSRFTokenEndpointStoreFailureIsLogged covers the token endpoint: the answer stays a generic 401 while the log line names the store failure.
func TestCSRFTokenEndpointStoreFailureIsLogged(t *testing.T) {
	var output bytes.Buffer
	logger := captureLogger(t, &output)
	engine, pool, authenticator := newLoginTestEngineWithLogger(t, logger)
	_, cookie := registerAndLogin(t, engine, "csrf.issue.store.failure@example.com")

	// requireAuth establishes the session first, so only the issue write that follows reaches the store.
	probed := engine.Group("", apiVersion(),
		requireAuth(authenticator),
		breakSessionStore(authenticator),
		csrfTokenHandler(logger, authenticator),
	)
	probed.GET("/probe-csrf", func(c *gin.Context) { c.Status(http.StatusOK) })

	request := apiRouteRequest(http.MethodGet, "/probe-csrf", "")
	request.AddCookie(cookie)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnauthorized, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"authentication required"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}

	logs := output.String()
	if !strings.Contains(logs, "csrf token issue failed") {
		t.Errorf("log = %q, want the store failure to be logged", logs)
	}
	assertNoLoggedSecret(t, logs, []string{rawCookieToken(cookie), cookie.Value, sessionIDOf(t, pool, cookie), registrationTestSecret})
}

// breakSessionStore closes the store handle so the lookup that follows fails the way a session-store outage would.
func breakSessionStore(authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := authenticator.Close(); err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
			return
		}
		c.Next()
	}
}

// captureLogger returns an INFO logger writing to output, so a test can assert which lines a route emits.
func captureLogger(t *testing.T, output io.Writer) *slog.Logger {
	t.Helper()

	logger, err := platformlogger.New(config.LogConfig{Level: "INFO", Format: "text"}, output)
	if err != nil {
		t.Fatalf("logger.New() error = %v", err)
	}
	return logger
}

// sessionIDOf reads the persisted id of the session a cookie authenticates.
func sessionIDOf(t *testing.T, pool *pgxpool.Pool, cookie *http.Cookie) string {
	t.Helper()

	var id string
	if err := pool.QueryRow(context.Background(),
		"SELECT id FROM sessions WHERE token_hash = $1", sessionTokenHash(rawCookieToken(cookie))).Scan(&id); err != nil {
		t.Fatalf("read session id error = %v", err)
	}
	return id
}

// assertNoLoggedSecret checks that a log line carries none of the values a caller must never see.
func assertNoLoggedSecret(t *testing.T, logs string, secrets []string) {
	t.Helper()

	for _, secret := range secrets {
		if strings.Contains(logs, secret) {
			t.Errorf("log = %q, must not contain %q", logs, secret)
		}
	}
}

// csrfToken serves the token endpoint for the given session cookie.
func csrfToken(t *testing.T, engine *gin.Engine, cookie *http.Cookie) string {
	t.Helper()

	recorder := serveCSRFToken(engine, cookie)
	if recorder.Code != http.StatusOK {
		t.Fatalf("csrf token status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	return decodeCSRFToken(t, recorder)
}

func serveCSRFToken(engine *gin.Engine, cookie *http.Cookie) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/auth/csrf", nil)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(recorder, request)
	return recorder
}

func decodeCSRFToken(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()

	var response map[string]string
	decodeRegistrationResponse(t, recorder.Body, &response)
	return response[csrfTokenField]
}

// assertGenericRejection checks one rejection body against the single message every CSRF and Origin failure answers.
func assertGenericRejection(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()

	if got, want := recorder.Body.String(), `{"error":"request rejected"}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

// serveLoginWithOrigin serves a login carrying the Origin header a browser client would send.
func serveLoginWithOrigin(engine *gin.Engine, body, origin string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/sessions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	engine.ServeHTTP(recorder, request)
	return recorder
}

// serveRegistrationWithOrigin serves a registration carrying the Origin header a browser client would send.
func serveRegistrationWithOrigin(engine *gin.Engine, body, origin string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/users", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	engine.ServeHTTP(recorder, request)
	return recorder
}
