package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/thecodearcher/limen"
)

const logoutEmail = "logout.session@example.com"

func TestLogoutRevokesOnlyTheCurrentSession(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	ctx := context.Background()

	if _, err := authenticator.Register(ctx, logoutEmail, registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	first, second := logoutLoginTwice(t, authenticator)

	revoked, err := authenticator.Logout(ctx, logoutRequest(second))
	if err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if !revoked {
		t.Error("Logout() revoked = false, want true for a valid session")
	}

	if _, err := authenticator.GetSession(logoutRequest(second)); err == nil {
		t.Error("GetSession() error = nil, want the revoked session to be rejected")
	}
	if _, err := authenticator.GetSession(logoutRequest(first)); err != nil {
		t.Errorf("GetSession() error = %v, want the other device's session to stay valid", err)
	}
	// The row is kept for auditing: only revoked_at changes.
	if !sessionRevoked(t, pool, rawSessionToken(t, second)) {
		t.Error("revoked_at = NULL for the logged-out session, want a revocation timestamp")
	}
	if sessionRevoked(t, pool, rawSessionToken(t, first)) {
		t.Error("revoked_at is set for the other session, want NULL (logout must not revoke other devices)")
	}
	if count := sessionCount(t, pool); count != 2 {
		t.Errorf("sessions = %d, want 2 (revocation must not delete rows)", count)
	}
}

func TestLogoutIsIdempotent(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	ctx := context.Background()

	if _, err := authenticator.Register(ctx, logoutEmail, registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	result, _, err := attemptLogin(authenticator, logoutEmail, registrationPassword)
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	request := logoutRequest(result)
	if _, err := authenticator.Logout(ctx, request); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}

	revoked, err := authenticator.Logout(ctx, logoutRequest(result))
	if err != nil {
		t.Fatalf("second Logout() error = %v, want nil for an already revoked session", err)
	}
	if revoked {
		t.Error("Logout() revoked = true, want false on a repeated logout")
	}
	if count := sessionCount(t, pool); count != 1 {
		t.Errorf("sessions = %d, want 1 (repeats must not create sessions)", count)
	}
	if !sessionRevoked(t, pool, rawSessionToken(t, result)) {
		t.Error("revoked_at = NULL after a repeated logout, want the first revocation timestamp")
	}
}

func TestLogoutWithoutAValidSessionRevokesNothing(t *testing.T) {
	tests := []struct {
		name    string
		request func(*limen.SessionResult) *http.Request
	}{
		{name: "no cookie", request: func(*limen.SessionResult) *http.Request {
			return httptest.NewRequest(http.MethodDelete, "/auth/sessions/current", nil)
		}},
		{name: "forged cookie", request: func(*limen.SessionResult) *http.Request {
			request := httptest.NewRequest(http.MethodDelete, "/auth/sessions/current", nil)
			request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "forged-token.signature"})
			return request
		}},
		{name: "signature from another secret", request: func(result *limen.SessionResult) *http.Request {
			request := httptest.NewRequest(http.MethodDelete, "/auth/sessions/current", nil)
			request.AddCookie(&http.Cookie{
				Name:  sessionCookieName,
				Value: signedCookieValue(rawSessionToken(t, result), []byte("not-the-configured-secret")),
			})
			return request
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := newIntegrationPool(t)
			authenticator := newIntegrationAuthenticator(t, pool)
			ctx := context.Background()

			if _, err := authenticator.Register(ctx, logoutEmail, registrationPassword); err != nil {
				t.Fatalf("Register() error = %v", err)
			}
			result, _, err := attemptLogin(authenticator, logoutEmail, registrationPassword)
			if err != nil {
				t.Fatalf("Login() error = %v", err)
			}

			revoked, err := authenticator.Logout(ctx, test.request(result))
			if err != nil {
				t.Fatalf("Logout() error = %v, want nil", err)
			}
			if revoked {
				t.Error("Logout() revoked = true, want false without a valid session")
			}
			if sessionCount(t, pool) != 1 || sessionRevoked(t, pool, rawSessionToken(t, result)) {
				t.Error("the valid session was revoked, want it untouched")
			}
			if _, err := authenticator.GetSession(logoutRequest(result)); err != nil {
				t.Errorf("GetSession() error = %v, want the session to stay valid", err)
			}
		})
	}
}

func TestLogoutRevokedSessionCannotAuthenticate(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	ctx := context.Background()

	if _, err := authenticator.Register(ctx, logoutEmail, registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	result, _, err := attemptLogin(authenticator, logoutEmail, registrationPassword)
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	if _, err := authenticator.Logout(ctx, logoutRequest(result)); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}

	if _, err := authenticator.GetSession(logoutRequest(result)); err == nil {
		t.Error("GetSession() error = nil, want the revoked session to be rejected")
	}
}

func TestLogoutRevocationFailureReturnsErrLogout(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)

	if _, err := authenticator.Register(context.Background(), logoutEmail, registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	result, _, err := attemptLogin(authenticator, logoutEmail, registrationPassword)
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	// A cancelled revocation context fails the write only after the session was validated, so the failure must surface instead of answering "no session".
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	revoked, err := authenticator.Logout(ctx, logoutRequest(result))
	if !errors.Is(err, ErrLogout) {
		t.Fatalf("Logout() error = %v, want %v", err, ErrLogout)
	}
	if revoked {
		t.Error("Logout() revoked = true, want false when revocation failed")
	}
	if sessionRevoked(t, pool, rawSessionToken(t, result)) {
		t.Error("revoked_at is set although revocation failed")
	}
}

func logoutLoginTwice(t *testing.T, authenticator *Authenticator) (*limen.SessionResult, *limen.SessionResult) {
	t.Helper()

	first, _, err := attemptLogin(authenticator, logoutEmail, registrationPassword)
	if err != nil {
		t.Fatalf("first Login() error = %v", err)
	}
	second, _, err := attemptLogin(authenticator, logoutEmail, registrationPassword)
	if err != nil {
		t.Fatalf("second Login() error = %v", err)
	}
	if first.Token == second.Token {
		t.Fatal("Login() issued the same token twice, want independent sessions")
	}
	return first, second
}

func logoutRequest(result *limen.SessionResult) *http.Request {
	request := httptest.NewRequest(http.MethodDelete, "/auth/sessions/current", nil)
	request.AddCookie(result.Cookie)
	return request
}

func rawSessionToken(t *testing.T, result *limen.SessionResult) string {
	t.Helper()

	token, _, ok := strings.Cut(result.Token, ".")
	if !ok || token == "" {
		t.Fatalf("token = %q, want the raw.signature format", result.Token)
	}
	return token
}

func sessionRevoked(t *testing.T, pool *pgxpool.Pool, rawToken string) bool {
	t.Helper()

	var revokedAt *time.Time
	err := pool.QueryRow(context.Background(), "SELECT revoked_at FROM sessions WHERE token_hash = $1", hashToken(rawToken)).Scan(&revokedAt)
	if err != nil {
		t.Fatalf("read revoked_at error = %v", err)
	}
	return revokedAt != nil
}
