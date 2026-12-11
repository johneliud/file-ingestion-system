package http

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// logoutDeadline bounds a logout whose revocation write is blocked: the session lookup must still finish so the failure reaches the revocation step.
const logoutDeadline = 2 * time.Second

func TestLogoutEndpointClearsSessionCookie(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	cookies := loginSessionCookies(t, engine, loginTestEmail)
	token := csrfToken(t, engine, cookies[1])

	recorder := serveLogoutWithToken(engine, cookies[1], token)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}

	issued := recorder.Result().Cookies()
	if len(issued) != 1 {
		t.Fatalf("cookies = %d, want exactly the session deletion cookie", len(issued))
	}
	cookie := issued[0]
	if cookie.Name != "__Host-session" {
		t.Errorf("cookie name = %q, want %q", cookie.Name, "__Host-session")
	}
	if cookie.Value != "" {
		t.Errorf("cookie value = %q, want the empty deletion value", cookie.Value)
	}
	if cookie.MaxAge != -1 {
		t.Errorf("cookie Max-Age = %d, want -1", cookie.MaxAge)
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

	body := recorder.Body.String()
	if body != "" {
		t.Errorf("body = %q, want none on 204", body)
	}
	for _, secret := range []string{cookies[0].Value, cookies[1].Value, registrationPassword, "token"} {
		if strings.Contains(body, secret) {
			t.Errorf("body = %q, must not contain %q", body, secret)
		}
	}
}

func TestLogoutEndpointPreservesOtherSessions(t *testing.T) {
	engine, pool, authenticator := newLoginTestEngine(t)
	cookies := loginSessionCookies(t, engine, loginTestEmail)
	token := csrfToken(t, engine, cookies[1])

	recorder := serveLogoutWithToken(engine, cookies[1], token)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}

	if _, err := authenticator.GetSession(cookieRequest(cookies[1])); err == nil {
		t.Error("GetSession() error = nil, want the logged-out cookie to be rejected")
	}
	validated, err := authenticator.GetSession(cookieRequest(cookies[0]))
	if err != nil {
		t.Fatalf("GetSession() error = %v, want the other session to stay valid", err)
	}
	if validated.User == nil || validated.User.Email != loginTestEmail {
		t.Errorf("GetSession() user = %v, want %q", validated.User, loginTestEmail)
	}

	var sessions, revoked int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	if sessions != 2 {
		t.Errorf("sessions = %d, want 2 (revocation must not delete rows or create sessions)", sessions)
	}
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM sessions WHERE revoked_at IS NOT NULL").Scan(&revoked); err != nil {
		t.Fatalf("count revoked sessions error = %v", err)
	}
	if revoked != 1 {
		t.Errorf("revoked sessions = %d, want exactly 1", revoked)
	}
}

func TestLogoutEndpointIsIdempotent(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	cookies := loginSessionCookies(t, engine, loginTestEmail)
	token := csrfToken(t, engine, cookies[1])

	if recorder := serveLogoutWithToken(engine, cookies[1], token); recorder.Code != http.StatusNoContent {
		t.Fatalf("first status = %d, want %d", recorder.Code, http.StatusNoContent)
	}

	// The revoked session carries no CSRF guard any more, so the repeated logout stays a 204.
	recorder := serveLogout(engine, cookies[1])
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("repeated status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}
	for _, internal := range []string{"goroutine", "panic", "SELECT", "stack", "limen", "error"} {
		if strings.Contains(recorder.Body.String(), internal) {
			t.Errorf("body = %q, must not contain %q", recorder.Body.String(), internal)
		}
	}
}

func TestLogoutEndpointWithoutCookie(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)

	recorder := serveLogout(engine, nil)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}

	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "__Host-session" {
		t.Fatalf("cookies = %v, want the session deletion cookie", cookies)
	}
}

func TestLogoutEndpointReturnsGeneric500(t *testing.T) {
	engine, pool, _ := newLoginTestEngine(t)
	cookies := loginSessionCookies(t, engine, loginTestEmail)
	// The token is issued before the lock so the request reaches the revocation write that the lock blocks.
	token := csrfToken(t, engine, cookies[1])

	// The row lock blocks the revocation write for this test only, so the request deadline converts it into a storage failure.
	lockSessionRow(t, pool, sessionTokenHash(rawCookieToken(cookies[1])))

	ctx, cancel := context.WithTimeout(context.Background(), logoutDeadline)
	defer cancel()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/auth/sessions/current", nil)
	request.AddCookie(cookies[1])
	request.Header.Set(csrfTokenHeader, token)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request = request.WithContext(ctx)
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusInternalServerError, recorder.Body.String())
	}
	if got, want := recorder.Body.String(), `{"error":"logout failed"}`; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
	for _, internal := range []string{"goroutine", "panic", "SELECT", "sql", "stack", "deadline", "lock", "pgx", "limen"} {
		if strings.Contains(recorder.Body.String(), internal) {
			t.Errorf("body = %q, must not contain %q", recorder.Body.String(), internal)
		}
	}
}

func TestLogoutRouteRequiresAuthenticator(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error { return nil })

	recorder := serveLogout(engine, nil)
	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d without an authenticator", recorder.Code, http.StatusNotFound)
	}
}

// loginSessionCookies registers the user and returns the two session cookies issued for it.
func loginSessionCookies(t *testing.T, engine *gin.Engine, email string) []*http.Cookie {
	t.Helper()

	registerLoginUser(t, engine, email)

	cookies := make([]*http.Cookie, 0, 2)
	for range 2 {
		recorder := serveLogin(engine, `{"email":"`+email+`","password":"`+registrationPassword+`"}`)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("login status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
		}
		issued := recorder.Result().Cookies()
		if len(issued) != 1 {
			t.Fatalf("cookies = %d, want exactly the session cookie", len(issued))
		}
		cookies = append(cookies, issued[0])
	}
	if cookies[0].Value == cookies[1].Value {
		t.Fatal("login issued the same cookie twice, want independent sessions")
	}
	return cookies
}

// serveLogout serves a logout carrying no synchronizer token.
func serveLogout(engine *gin.Engine, cookie *http.Cookie) *httptest.ResponseRecorder {
	return serveLogoutWithToken(engine, cookie, "")
}

// serveLogoutWithToken serves a logout carrying the synchronizer token a state-changing request must present.
func serveLogoutWithToken(engine *gin.Engine, cookie *http.Cookie, token string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/auth/sessions/current", nil)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	request.Header.Set(csrfTokenHeader, token)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(recorder, request)
	return recorder
}

func cookieRequest(cookie *http.Cookie) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(cookie)
	return request
}

func rawCookieToken(cookie *http.Cookie) string {
	token, _, _ := strings.Cut(cookie.Value, ".")
	return token
}

// sessionTokenHash reproduces the store's SHA-256 token hash, which is the only trace a session leaves of its token.
func sessionTokenHash(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

// lockSessionRow holds a row lock on the session for the rest of the test so every write to that row blocks.
func lockSessionRow(t *testing.T, pool *pgxpool.Pool, tokenHash string) {
	t.Helper()

	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire pool connection error = %v", err)
	}
	t.Cleanup(conn.Release)
	t.Cleanup(func() {
		if _, err := conn.Exec(context.Background(), "ROLLBACK"); err != nil {
			t.Errorf("rollback error = %v", err)
		}
	})

	if _, err := conn.Exec(context.Background(), "BEGIN"); err != nil {
		t.Fatalf("begin error = %v", err)
	}
	if _, err := conn.Exec(context.Background(), "SELECT id FROM sessions WHERE token_hash = $1 FOR UPDATE", tokenHash); err != nil {
		t.Fatalf("lock session row error = %v", err)
	}
}
