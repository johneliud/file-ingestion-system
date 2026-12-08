package auth

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/thecodearcher/limen"
)

// loginEmail is the account the successful-login tests sign in with.
const loginEmail = "login.session@example.com"

func TestLoginCreatesSession(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	ctx := context.Background()

	if _, err := authenticator.Register(ctx, loginEmail, registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	before := time.Now()
	result, user, err := attemptLogin(authenticator, loginEmail, registrationPassword)
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if result == nil || result.Cookie == nil {
		t.Fatalf("Login() result = %v, want a session result with a cookie", result)
	}
	if user == nil || user.Email != loginEmail {
		t.Fatalf("Login() user = %v, want %q", user, loginEmail)
	}
	if user.Password != nil {
		t.Error("Login() returned a password hash, want none")
	}

	rawToken, signed, ok := strings.Cut(result.Token, ".")
	if !ok || rawToken == "" || signed == "" {
		t.Fatalf("Login() token = %q, want the raw.signature format", result.Token)
	}
	if result.Cookie.Name != sessionCookieName {
		t.Errorf("cookie name = %q, want %q", result.Cookie.Name, sessionCookieName)
	}
	if result.Cookie.Value != result.Token {
		t.Errorf("cookie value = %q, want the signed token", result.Cookie.Value)
	}

	if count := sessionCount(t, pool); count != 1 {
		t.Fatalf("sessions = %d, want exactly 1", count)
	}

	var (
		tokenHash  string
		userID     string
		expiresAt  time.Time
		lastSeenAt time.Time
		csrfHash   string
		revokedAt  *time.Time
	)
	err = pool.QueryRow(ctx, `
		SELECT token_hash, user_id, expires_at, last_seen_at, csrf_token_hash, revoked_at
		FROM sessions`).
		Scan(&tokenHash, &userID, &expiresAt, &lastSeenAt, &csrfHash, &revokedAt)
	if err != nil {
		t.Fatalf("read session error = %v", err)
	}

	if tokenHash != hashToken(rawToken) {
		t.Errorf("token_hash = %q, want the SHA-256 hash of the raw token", tokenHash)
	}
	if userID != user.ID {
		t.Errorf("user_id = %q, want %v", userID, user.ID)
	}
	if revokedAt != nil {
		t.Errorf("revoked_at = %v, want NULL", revokedAt)
	}

	var rawTokenRows int
	err = pool.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE token_hash = $1 OR csrf_token_hash = $1", rawToken).
		Scan(&rawTokenRows)
	if err != nil {
		t.Fatalf("count raw token rows error = %v", err)
	}
	if rawTokenRows != 0 {
		t.Errorf("rows containing the raw token = %d, want 0", rawTokenRows)
	}

	// Absolute expiry follows the approved 30-day session policy; PostgreSQL
	// stores microseconds, so a one-minute tolerance covers clock and write
	// latency.
	wantExpiry := before.Add(sessionDuration)
	if expiresAt.Before(wantExpiry.Add(-time.Minute)) || expiresAt.After(wantExpiry.Add(time.Minute)) {
		t.Errorf("expires_at = %v, want about %v", expiresAt, wantExpiry)
	}
	if lastSeenAt.Before(before.Add(-time.Minute)) || lastSeenAt.After(time.Now().Add(time.Minute)) {
		t.Errorf("last_seen_at = %v, want a timestamp about now", lastSeenAt)
	}

	// The CSRF column holds the placeholder hash from the session store; a real
	// token is minted by IssueCSRFToken in a later issue.
	if len(csrfHash) != 64 {
		t.Errorf("csrf_token_hash length = %d, want 64", len(csrfHash))
	} else if _, decodeErr := hex.DecodeString(csrfHash); decodeErr != nil {
		t.Errorf("csrf_token_hash = %q, want a hex SHA-256 hash", csrfHash)
	}
	if csrfHash == hashToken(rawToken) {
		t.Error("csrf_token_hash must not be derived from the session token")
	}
}

func TestLoginSessionCookieAuthenticates(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)

	if _, err := authenticator.Register(context.Background(), loginEmail, registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	result, _, err := attemptLogin(authenticator, loginEmail, registrationPassword)
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if result.Cookie == nil {
		t.Fatal("Login() cookie = nil, want a session cookie")
	}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(result.Cookie)

	validated, err := authenticator.GetSession(request)
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if validated.User == nil {
		t.Fatal("GetSession() user = nil, want the logged-in user")
	}
	if validated.User.Email != loginEmail {
		t.Errorf("GetSession() user email = %q, want %q", validated.User.Email, loginEmail)
	}
	if validated.Session == nil {
		t.Fatal("GetSession() session = nil, want a session")
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	ctx := context.Background()

	if _, err := authenticator.Register(ctx, loginEmail, registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	const wrongPassword = "definitely not the registered password"
	result, user, err := attemptLogin(authenticator, loginEmail, wrongPassword)
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login() error = %v, want %v", err, ErrInvalidCredentials)
	}
	if errors.Is(err, ErrLogin) {
		t.Errorf("Login() error = %v, must not be a generic login failure", err)
	}
	if result != nil || user != nil {
		t.Errorf("Login() = (%v, %v), want (nil, nil) on failure", result, user)
	}
	if strings.Contains(err.Error(), wrongPassword) {
		t.Errorf("Login() error %q must not contain the password", err.Error())
	}
	if count := sessionCount(t, pool); count != 0 {
		t.Errorf("sessions = %d, want 0 (a failed login must not create a session)", count)
	}
}

func TestLoginRejectsUnknownEmail(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)

	const unknownEmail = "unknown.login@example.com"
	result, user, err := attemptLogin(authenticator, unknownEmail, registrationPassword)
	// Unknown email and wrong password must be the same sentinel so no
	// caller can tell an existing account from a missing one.
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login() error = %v, want %v (the same sentinel as a wrong password)", err, ErrInvalidCredentials)
	}
	if result != nil || user != nil {
		t.Errorf("Login() = (%v, %v), want (nil, nil) on failure", result, user)
	}
	if strings.Contains(err.Error(), unknownEmail) {
		t.Errorf("Login() error %q must not echo the submitted email", err.Error())
	}
	if count := sessionCount(t, pool); count != 0 {
		t.Errorf("sessions = %d, want 0 (a failed login must not create a session)", count)
	}
}

func TestLoginAcceptsCaseInsensitiveEmail(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)

	if _, err := authenticator.Register(context.Background(), "Mixed@Example.com", registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	result, user, err := attemptLogin(authenticator, "mixed@example.com", registrationPassword)
	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if result == nil || result.Cookie == nil {
		t.Fatal("Login() did not return a session cookie")
	}
	if user == nil || user.Email != "mixed@example.com" {
		t.Errorf("Login() user = %v, want %q", user, "mixed@example.com")
	}
}

func TestLoginRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name     string
		email    string
		password string
	}{
		{name: "empty email", email: "", password: registrationPassword},
		{name: "blank email", email: "   ", password: registrationPassword},
		{name: "malformed email", email: "not-an-email", password: registrationPassword},
		{name: "empty password", email: "user@example.com", password: ""},
		{name: "over-long password", email: "user@example.com", password: strings.Repeat("a", 129)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := newIntegrationPool(t)
			authenticator := newIntegrationAuthenticator(t, pool)

			result, user, err := attemptLogin(authenticator, test.email, test.password)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("Login() error = %v, want %v", err, ErrInvalidInput)
			}
			if result != nil || user != nil {
				t.Errorf("Login() = (%v, %v), want (nil, nil) on invalid input", result, user)
			}
			if count := sessionCount(t, pool); count != 0 {
				t.Errorf("sessions = %d, want 0", count)
			}
		})
	}
}

func TestLoginErrorsNeverContainThePassword(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)

	if _, err := authenticator.Register(context.Background(), loginEmail, registrationPassword); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	const password = "super secret login phrase 42"
	attempts := []struct {
		name     string
		email    string
		password string
	}{
		{name: "wrong password", email: loginEmail, password: password},
		{name: "unknown email", email: "no.such.user@example.com", password: password},
		{name: "over-long password", email: loginEmail, password: password + strings.Repeat("!", 200)},
	}

	for _, attempt := range attempts {
		t.Run(attempt.name, func(t *testing.T) {
			_, _, err := attemptLogin(authenticator, attempt.email, attempt.password)
			if err == nil {
				t.Fatal("Login() error = nil, want an error")
			}
			if strings.Contains(err.Error(), attempt.password) {
				t.Errorf("Login() error %q must not contain the password", err.Error())
			}
		})
	}
}

// attemptLogin performs a login against a throwaway request and recorder.
func attemptLogin(a *Authenticator, email, password string) (*limen.SessionResult, *limen.User, error) {
	request := httptest.NewRequest(http.MethodPost, "/auth/sessions", nil)
	return a.Login(request.Context(), request, httptest.NewRecorder(), email, password)
}

// sessionCount returns the number of rows in the sessions table.
func sessionCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()

	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM sessions").Scan(&count); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	return count
}
