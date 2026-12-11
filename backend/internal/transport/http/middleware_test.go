package http

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Approved session policy: 30-day absolute expiry and a 7-day inactivity timeout (docs/database-design-specification.md, section 4.2).
const (
	testSessionDuration    = 30 * 24 * time.Hour
	testSessionIdleTimeout = 7 * 24 * time.Hour
)

func TestCurrentUserEndpointReturnsTheAuthenticatedIdentity(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	id, cookie := registerAndLogin(t, engine, "current.user@example.com")

	recorder := serveCurrentUser(engine, cookie)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}

	body := recorder.Body.String()
	if want := fmt.Sprintf(`{"id":%q,"email":"current.user@example.com"}`, id); body != want {
		t.Errorf("body = %s, want %s", body, want)
	}
	if setCookie := recorder.Header().Get("Set-Cookie"); setCookie != "" {
		t.Errorf("Set-Cookie = %q, want none on a protected request", setCookie)
	}
	rawToken, _, _ := strings.Cut(cookie.Value, ".")
	for _, secret := range []string{registrationPassword, rawToken, cookie.Value, "password", "token", "session"} {
		if strings.Contains(body, secret) {
			t.Errorf("body = %s, must not contain %q", body, secret)
		}
	}
}

func TestCurrentUserEndpointSelectsTheRequestedSession(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	firstID, firstCookie := registerAndLogin(t, engine, "session.one@example.com")
	secondID, secondCookie := registerAndLogin(t, engine, "session.two@example.com")

	// The second user is requested first: an identity cached from the first request must not be reused.
	tests := []struct {
		name   string
		id     string
		email  string
		cookie *http.Cookie
	}{
		{name: "the second user's session", id: secondID, email: "session.two@example.com", cookie: secondCookie},
		{name: "the first user's session", id: firstID, email: "session.one@example.com", cookie: firstCookie},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := serveCurrentUser(engine, test.cookie)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
			}

			var user identity
			decodeRegistrationResponse(t, recorder.Body, &user)
			if user.ID != test.id {
				t.Errorf("id = %v, want %q (no identity may leak between sessions)", user.ID, test.id)
			}
			if user.Email != test.email {
				t.Errorf("email = %q, want %q", user.Email, test.email)
			}
		})
	}
}

func TestCurrentUserEndpointRejectsSessionsUniformly(t *testing.T) {
	for _, test := range unauthenticatedCases() {
		t.Run(test.name, func(t *testing.T) {
			engine, _, _ := newLoginTestEngine(t)

			recorder := test.serve(t, engine)
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnauthorized, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"authentication required"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}
			if setCookie := recorder.Header().Get("Set-Cookie"); setCookie != "" {
				t.Errorf("Set-Cookie = %q, want none: the middleware must not clear the cookie", setCookie)
			}
		})
	}
}

func TestUnauthenticatedBodiesAreIdentical(t *testing.T) {
	var bodies []string
	for _, test := range unauthenticatedCases() {
		engine, _, _ := newLoginTestEngine(t)
		bodies = append(bodies, test.serve(t, engine).Body.String())
	}

	for _, body := range bodies {
		if body != bodies[0] {
			t.Errorf("body = %s, want %s for every failure class", body, bodies[0])
		}
	}

	response := bodies[0]
	if response != `{"error":"authentication required"}` {
		t.Errorf("body = %s, want the single generic message", response)
	}
	for _, internal := range []string{"goroutine", "panic", "SELECT", "sql", "stack", "token", "cookie", "expired", "revoked", "signature", "limen"} {
		if strings.Contains(response, internal) {
			t.Errorf("body = %s, must not contain %q", response, internal)
		}
	}
}

func TestCurrentUserEndpointRejectsExpiredSessions(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name       string
		expiresAt  time.Time
		lastSeenAt time.Time
	}{
		{
			name:       "absolute expiry",
			expiresAt:  now.Add(-time.Hour),
			lastSeenAt: now,
		},
		// Absolute expiry is still ahead, but the session was idle past the inactivity timeout.
		{
			name:       "inactivity expiry",
			expiresAt:  now.Add(testSessionDuration),
			lastSeenAt: now.Add(-testSessionIdleTimeout - time.Minute),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			engine, pool, _ := newLoginTestEngine(t)
			userID, _ := registerAndLogin(t, engine, "expired.user@example.com")
			rawToken := "expired-session-token-" + uuid.NewString()
			seedSessionRow(t, pool, userID, rawToken, test.expiresAt, test.lastSeenAt)

			recorder := serveCurrentUser(engine, signedSessionCookie(rawToken))
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusUnauthorized, recorder.Body.String())
			}
			if got, want := recorder.Body.String(), `{"error":"authentication required"}`; got != want {
				t.Errorf("body = %s, want %s", got, want)
			}

			// Expiry is enforced by deleting the session during validation, so the row is kept as a revocation record.
			var revokedAt *time.Time
			err := pool.QueryRow(context.Background(), "SELECT revoked_at FROM sessions WHERE token_hash = $1", sessionTokenHash(rawToken)).
				Scan(&revokedAt)
			if err != nil {
				t.Fatalf("read revoked_at error = %v", err)
			}
			if revokedAt == nil {
				t.Error("revoked_at = NULL, want the expired session to be revoked")
			}
		})
	}
}

func TestHealthEndpointsRemainOpenWithoutASession(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)

	for _, path := range []string{"/health/live", "/health/ready"} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Errorf("%s status = %d, want %d without a session, body = %s", path, recorder.Code, http.StatusOK, recorder.Body.String())
		}
	}
}

func TestCurrentUserRouteRequiresAuthenticator(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error { return nil })

	recorder := serveCurrentUser(engine, nil)
	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d without an authenticator", recorder.Code, http.StatusNotFound)
	}
}

// unauthenticatedCase serves one protected request whose session must fail validation.
type unauthenticatedCase struct {
	name  string
	serve func(*testing.T, *gin.Engine) *httptest.ResponseRecorder
}

// unauthenticatedCases covers every session failure class, all of which must answer the same 401.
func unauthenticatedCases() []unauthenticatedCase {
	return []unauthenticatedCase{
		{
			name: "no cookie",
			serve: func(_ *testing.T, engine *gin.Engine) *httptest.ResponseRecorder {
				return serveCurrentUser(engine, nil)
			},
		},
		{
			name: "garbage cookie value",
			serve: func(_ *testing.T, engine *gin.Engine) *httptest.ResponseRecorder {
				return serveCurrentUser(engine, &http.Cookie{Name: "__Host-session", Value: "not-a-session"})
			},
		},
		{
			name: "valid signature over an unknown token",
			serve: func(_ *testing.T, engine *gin.Engine) *httptest.ResponseRecorder {
				return serveCurrentUser(engine, signedSessionCookie("unknown-session-token-"+uuid.NewString()))
			},
		},
		{
			name: "session revoked by logout",
			serve: func(t *testing.T, engine *gin.Engine) *httptest.ResponseRecorder {
				_, cookie := registerAndLogin(t, engine, "revoked.user@example.com")

				recorder := serveLogoutWithToken(engine, cookie, csrfToken(t, engine, cookie))
				if recorder.Code != http.StatusNoContent {
					t.Fatalf("logout status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
				}
				return serveCurrentUser(engine, cookie)
			},
		},
	}
}

// registerAndLogin creates the account and returns its id with a fresh session cookie.
func registerAndLogin(t *testing.T, engine *gin.Engine, email string) (string, *http.Cookie) {
	t.Helper()

	registerLoginUser(t, engine, email)

	recorder := serveLogin(engine, `{"email":"`+email+`","password":"`+registrationPassword+`"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("login status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}
	issued := recorder.Result().Cookies()
	if len(issued) != 1 {
		t.Fatalf("cookies = %d, want exactly the session cookie", len(issued))
	}

	var created struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	}
	decodeRegistrationResponse(t, recorder.Body, &created)
	if created.ID == "" {
		t.Fatal("login response carries no user id")
	}
	return created.ID, issued[0]
}

func serveCurrentUser(engine *gin.Engine, cookie *http.Cookie) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/auth/users/me", nil)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(recorder, request)
	return recorder
}

// signedSessionCookie signs a raw token the way Limen does, so validation reaches the session lookup.
func signedSessionCookie(rawToken string) *http.Cookie {
	return &http.Cookie{
		Name:  "__Host-session",
		Value: signedSessionValue(rawToken, []byte(registrationTestSecret)),
	}
}

func signedSessionValue(rawToken string, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(rawToken))
	return rawToken + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// seedSessionRow writes a session the login endpoint could not have produced.
func seedSessionRow(t *testing.T, pool *pgxpool.Pool, userID, rawToken string, expiresAt, lastSeenAt time.Time) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`INSERT INTO sessions (id, user_id, token_hash, csrf_token_hash, expires_at, last_seen_at)
		 VALUES (gen_random_uuid(), $1, $2, $3, $4, $5)`,
		userID, sessionTokenHash(rawToken), sessionTokenHash("csrf-placeholder"), expiresAt, lastSeenAt,
	)
	if err != nil {
		t.Fatalf("insert session error = %v", err)
	}
}
