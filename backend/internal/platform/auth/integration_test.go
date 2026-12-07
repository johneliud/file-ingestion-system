package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/thecodearcher/limen"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// integrationMigrationsDir is the repository migrations directory, relative to
// this package.
const integrationMigrationsDir = "../../../migrations"

func TestIntegrationSessionTokenStoredAsHash(t *testing.T) {
	pool := newIntegrationPool(t)
	store := newIntegrationStore(t, pool)
	userID := seedUser(t, pool, "hash@example.com")
	token := "raw-session-token-" + uuid.NewString()

	now := time.Now()
	err := store.Set(context.Background(), &limen.Session{
		Token:      token,
		UserID:     userID,
		CreatedAt:  now,
		ExpiresAt:  now.Add(sessionDuration),
		LastAccess: now,
	})
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}

	var storedHash string
	err = pool.QueryRow(context.Background(), "SELECT token_hash FROM sessions WHERE user_id = $1", userID).Scan(&storedHash)
	if err != nil {
		t.Fatalf("read token_hash error = %v", err)
	}
	if storedHash != hashToken(token) {
		t.Errorf("token_hash = %q, want %q", storedHash, hashToken(token))
	}
	if strings.Contains(storedHash, token) {
		t.Errorf("token_hash = %q, must not contain the raw token", storedHash)
	}

	var rows int
	err = pool.QueryRow(context.Background(), "SELECT count(*) FROM sessions WHERE token_hash = $1 OR csrf_token_hash = $1", token).Scan(&rows)
	if err != nil {
		t.Fatalf("count raw token rows error = %v", err)
	}
	if rows != 0 {
		t.Errorf("rows containing the raw token = %d, want 0", rows)
	}
}

func TestIntegrationSessionStoreAcceptsLimenFieldPayload(t *testing.T) {
	pool := newIntegrationPool(t)
	store := newIntegrationStore(t, pool)
	userID := seedUser(t, pool, "payload@example.com")
	token := "payload-session-token-" + uuid.NewString()
	now := time.Now()

	// This is the payload shape Limen's session manager uses when it creates a
	// session. The metadata entry has no column in the approved schema and must
	// be ignored.
	err := store.Set(context.Background(), map[limen.SchemaField]any{
		limen.SessionSchemaTokenField:      token,
		limen.SessionSchemaUserIDField:     userID,
		limen.SessionSchemaCreatedAtField:  now,
		limen.SessionSchemaExpiresAtField:  now.Add(sessionDuration),
		limen.SessionSchemaLastAccessField: now,
		limen.SessionSchemaMetadataField:   `{"ip_address":"127.0.0.1"}`,
	})
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}

	session, err := store.Get(context.Background(), token)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if session.UserID != userID {
		t.Errorf("Get() user id = %v, want %q", session.UserID, userID)
	}
	if session.Token != token {
		t.Errorf("Get() token = %q, want the raw token", session.Token)
	}
}

func TestIntegrationSessionStoreUpsertKeepsCSRFHash(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	store := newIntegrationStore(t, pool)
	userID := seedUser(t, pool, "upsert@example.com")
	token := "upsert-session-token-" + uuid.NewString()
	now := time.Now()

	err := store.Set(context.Background(), &limen.Session{
		Token:      token,
		UserID:     userID,
		CreatedAt:  now,
		ExpiresAt:  now.Add(sessionDuration),
		LastAccess: now,
	})
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}

	session, err := store.Get(context.Background(), token)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	csrfToken, err := authenticator.IssueCSRFToken(context.Background(), session.ID.(string))
	if err != nil {
		t.Fatalf("IssueCSRFToken() error = %v", err)
	}

	// An activity write must not replace the issued CSRF token.
	session.LastAccess = now.Add(time.Minute)
	if err := store.Set(context.Background(), session); err != nil {
		t.Fatalf("Set() update error = %v", err)
	}

	var storedHash string
	err = pool.QueryRow(context.Background(), "SELECT csrf_token_hash FROM sessions WHERE token_hash = $1", hashToken(token)).Scan(&storedHash)
	if err != nil {
		t.Fatalf("read csrf_token_hash error = %v", err)
	}
	if storedHash != hashToken(csrfToken) {
		t.Errorf("csrf_token_hash = %q, want %q", storedHash, hashToken(csrfToken))
	}

	var count int
	err = pool.QueryRow(context.Background(), "SELECT count(*) FROM sessions WHERE token_hash = $1", hashToken(token)).Scan(&count)
	if err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	if count != 1 {
		t.Errorf("session rows = %d, want 1", count)
	}
}

func TestIntegrationGetReturnsNotFoundForUnknownAndRevokedTokens(t *testing.T) {
	pool := newIntegrationPool(t)
	store := newIntegrationStore(t, pool)
	userID := seedUser(t, pool, "not-found@example.com")
	token := "not-found-session-token-" + uuid.NewString()
	now := time.Now()
	seedSession(t, pool, userID, token, now, now.Add(sessionDuration), now)

	if _, err := store.Get(context.Background(), "unknown-token"); !errors.Is(err, limen.ErrRecordNotFound) {
		t.Errorf("Get() error = %v, want %v", err, limen.ErrRecordNotFound)
	}

	if err := store.Delete(context.Background(), token); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := store.Get(context.Background(), token); !errors.Is(err, limen.ErrRecordNotFound) {
		t.Errorf("Get() error = %v, want %v", err, limen.ErrRecordNotFound)
	}
}

func TestIntegrationRevokeAllAndListSessions(t *testing.T) {
	pool := newIntegrationPool(t)
	store := newIntegrationStore(t, pool)
	userID := seedUser(t, pool, "list@example.com")
	otherUserID := seedUser(t, pool, "list-other@example.com")
	ctx := context.Background()
	now := time.Now()

	seedSession(t, pool, userID, "list-active-"+uuid.NewString(), now, now.Add(sessionDuration), now)
	seedSession(t, pool, userID, "list-expired-"+uuid.NewString(), now.Add(-2*sessionDuration), now.Add(-sessionDuration), now)
	seedSession(t, pool, otherUserID, "list-other-"+uuid.NewString(), now, now.Add(sessionDuration), now)

	sessions, err := store.ListByUserID(ctx, userID)
	if err != nil {
		t.Fatalf("ListByUserID() error = %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("ListByUserID() sessions = %d, want 1 (the expired session must be excluded)", len(sessions))
	}
	if sessions[0].UserID != userID {
		t.Errorf("ListByUserID() user id = %v, want %q", sessions[0].UserID, userID)
	}

	if err := store.DeleteByUserID(ctx, userID); err != nil {
		t.Fatalf("DeleteByUserID() error = %v", err)
	}

	sessions, err = store.ListByUserID(ctx, userID)
	if err != nil {
		t.Fatalf("ListByUserID() error = %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("ListByUserID() sessions = %d, want 0 after revocation", len(sessions))
	}

	var revoked int
	err = pool.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE user_id = $1 AND revoked_at IS NOT NULL", userID).Scan(&revoked)
	if err != nil {
		t.Fatalf("count revoked sessions error = %v", err)
	}
	if revoked != 2 {
		t.Errorf("revoked sessions = %d, want 2 (every session of the user that was not revoked yet)", revoked)
	}

	var otherRevoked int
	err = pool.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE user_id = $1 AND revoked_at IS NOT NULL", otherUserID).Scan(&otherRevoked)
	if err != nil {
		t.Fatalf("count revoked sessions of the other user error = %v", err)
	}
	if otherRevoked != 0 {
		t.Errorf("revoked sessions of the other user = %d, want 0", otherRevoked)
	}
}

func TestIntegrationValidSessionLoadsUser(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	userID := seedUser(t, pool, "valid@example.com")
	token := "valid-session-token-" + uuid.NewString()

	now := time.Now()
	sessionID := seedSession(t, pool, userID, token, now, now.Add(sessionDuration), now)

	validated, err := authenticator.GetSession(sessionRequest(token))
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if validated.User == nil {
		t.Fatal("GetSession() user = nil, want seeded user")
	}
	if validated.User.Email != "valid@example.com" {
		t.Errorf("GetSession() user email = %q, want %q", validated.User.Email, "valid@example.com")
	}
	if validated.Session == nil {
		t.Fatal("GetSession() session = nil, want session")
	}
	if validated.Session.ID != sessionID {
		t.Errorf("GetSession() session id = %v, want %q", validated.Session.ID, sessionID)
	}
	if validated.Session.Token != token {
		t.Errorf("GetSession() session token = %q, want the raw token", validated.Session.Token)
	}
}

func TestIntegrationRevokedSessionIsRejected(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	store := newIntegrationStore(t, pool)
	userID := seedUser(t, pool, "revoked@example.com")
	token := "revoked-session-token-" + uuid.NewString()

	now := time.Now()
	seedSession(t, pool, userID, token, now, now.Add(sessionDuration), now)

	if _, err := authenticator.GetSession(sessionRequest(token)); err != nil {
		t.Fatalf("GetSession() before revocation error = %v", err)
	}

	if err := store.Delete(context.Background(), token); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}

	if _, err := authenticator.GetSession(sessionRequest(token)); err == nil {
		t.Fatal("GetSession() after revocation error = nil, want error")
	}

	var revokedAt *time.Time
	err := pool.QueryRow(context.Background(), "SELECT revoked_at FROM sessions WHERE token_hash = $1", hashToken(token)).Scan(&revokedAt)
	if err != nil {
		t.Fatalf("read revoked_at error = %v", err)
	}
	if revokedAt == nil {
		t.Error("revoked_at = NULL, want a revocation timestamp")
	}
}

func TestIntegrationExpiredSessionIsRejected(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	userID := seedUser(t, pool, "expired@example.com")
	token := "expired-session-token-" + uuid.NewString()

	now := time.Now()
	seedSession(t, pool, userID, token, now.Add(-2*sessionDuration), now.Add(-sessionDuration), now)

	if _, err := authenticator.GetSession(sessionRequest(token)); err == nil {
		t.Fatal("GetSession() error = nil, want error for an absolutely expired session")
	}
}

func TestIntegrationInactiveSessionIsRejected(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	userID := seedUser(t, pool, "inactive@example.com")
	token := "inactive-session-token-" + uuid.NewString()

	now := time.Now()
	// The absolute expiry is still in the future, but the session has been idle
	// for longer than the inactivity timeout.
	seedSession(t, pool, userID, token, now.Add(-sessionIdleTimeout-time.Hour), now.Add(sessionDuration), now.Add(-sessionIdleTimeout-time.Minute))

	if _, err := authenticator.GetSession(sessionRequest(token)); err == nil {
		t.Fatal("GetSession() error = nil, want error for an inactivity-expired session")
	}
}

func TestIntegrationLastSeenUpdatedAfterActivityInterval(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	userID := seedUser(t, pool, "activity@example.com")

	t.Run("within the activity interval", func(t *testing.T) {
		token := "recent-session-token-" + uuid.NewString()
		now := time.Now()
		// PostgreSQL stores microseconds, so the expectation is truncated too.
		lastSeen := now.Add(-time.Minute).Truncate(time.Microsecond)
		seedSession(t, pool, userID, token, now, now.Add(sessionDuration), lastSeen)

		if _, err := authenticator.GetSession(sessionRequest(token)); err != nil {
			t.Fatalf("GetSession() error = %v", err)
		}

		stored := readLastSeen(t, pool, hashToken(token))
		if !stored.Equal(lastSeen) {
			t.Errorf("last_seen_at = %v, want %v (unchanged within the activity interval)", stored, lastSeen)
		}
	})

	t.Run("after the activity interval", func(t *testing.T) {
		token := "stale-session-token-" + uuid.NewString()
		now := time.Now()
		lastSeen := now.Add(-sessionActivityCheckInterval - time.Minute).Truncate(time.Microsecond)
		seedSession(t, pool, userID, token, now, now.Add(sessionDuration), lastSeen)

		if _, err := authenticator.GetSession(sessionRequest(token)); err != nil {
			t.Fatalf("GetSession() error = %v", err)
		}

		stored := readLastSeen(t, pool, hashToken(token))
		if !stored.After(lastSeen) {
			t.Errorf("last_seen_at = %v, want a value after %v", stored, lastSeen)
		}
	})
}

func TestIntegrationCSRFTokenLifecycle(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	userID := seedUser(t, pool, "csrf@example.com")
	token := "csrf-session-token-" + uuid.NewString()

	now := time.Now()
	sessionID := seedSession(t, pool, userID, token, now, now.Add(sessionDuration), now)
	ctx := context.Background()

	issued, err := authenticator.IssueCSRFToken(ctx, sessionID)
	if err != nil {
		t.Fatalf("IssueCSRFToken() error = %v", err)
	}
	if issued == "" {
		t.Fatal("IssueCSRFToken() token = empty, want a token")
	}

	var storedHash string
	err = pool.QueryRow(ctx, "SELECT csrf_token_hash FROM sessions WHERE id = $1", sessionID).Scan(&storedHash)
	if err != nil {
		t.Fatalf("read csrf_token_hash error = %v", err)
	}
	if storedHash != hashToken(issued) {
		t.Errorf("csrf_token_hash = %q, want %q", storedHash, hashToken(issued))
	}
	if strings.Contains(storedHash, issued) {
		t.Errorf("csrf_token_hash = %q, must not contain the raw token", storedHash)
	}

	valid, err := authenticator.ValidateCSRFToken(ctx, sessionID, issued)
	if err != nil {
		t.Fatalf("ValidateCSRFToken() error = %v", err)
	}
	if !valid {
		t.Error("ValidateCSRFToken() = false, want true for the issued token")
	}

	valid, err = authenticator.ValidateCSRFToken(ctx, sessionID, issued+"tampered")
	if err != nil {
		t.Fatalf("ValidateCSRFToken() error = %v", err)
	}
	if valid {
		t.Error("ValidateCSRFToken() = true, want false for a tampered token")
	}

	reissued, err := authenticator.IssueCSRFToken(ctx, sessionID)
	if err != nil {
		t.Fatalf("IssueCSRFToken() reissue error = %v", err)
	}
	if reissued == issued {
		t.Error("IssueCSRFToken() reissue returned the same token, want a new one")
	}

	valid, err = authenticator.ValidateCSRFToken(ctx, sessionID, issued)
	if err != nil {
		t.Fatalf("ValidateCSRFToken() error = %v", err)
	}
	if valid {
		t.Error("ValidateCSRFToken() = true, want false for the replaced token")
	}

	valid, err = authenticator.ValidateCSRFToken(ctx, sessionID, reissued)
	if err != nil {
		t.Fatalf("ValidateCSRFToken() error = %v", err)
	}
	if !valid {
		t.Error("ValidateCSRFToken() = false, want true for the reissued token")
	}
}

func TestIntegrationCSRFTokenRejectedForInactiveSessions(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	store := newIntegrationStore(t, pool)
	userID := seedUser(t, pool, "csrf-inactive@example.com")
	ctx := context.Background()

	t.Run("revoked session", func(t *testing.T) {
		token := "csrf-revoked-token-" + uuid.NewString()
		now := time.Now()
		sessionID := seedSession(t, pool, userID, token, now, now.Add(sessionDuration), now)

		if err := store.Delete(ctx, token); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}

		if _, err := authenticator.IssueCSRFToken(ctx, sessionID); err == nil {
			t.Error("IssueCSRFToken() error = nil, want error for a revoked session")
		}
		if _, err := authenticator.ValidateCSRFToken(ctx, sessionID, "any-token"); err == nil {
			t.Error("ValidateCSRFToken() error = nil, want error for a revoked session")
		}
	})

	t.Run("expired session", func(t *testing.T) {
		token := "csrf-expired-token-" + uuid.NewString()
		now := time.Now()
		sessionID := seedSession(t, pool, userID, token, now.Add(-2*sessionDuration), now.Add(-sessionDuration), now)

		if _, err := authenticator.IssueCSRFToken(ctx, sessionID); err == nil {
			t.Error("IssueCSRFToken() error = nil, want error for an expired session")
		}
		if _, err := authenticator.ValidateCSRFToken(ctx, sessionID, "any-token"); err == nil {
			t.Error("ValidateCSRFToken() error = nil, want error for an expired session")
		}
	})
}

// newIntegrationPool returns a pool against the test database with the
// repository migrations applied and the test tables emptied.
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

// applyMigrations applies the repository migrations to the test database.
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

// truncateTables empties the tables the integration tests use.
func truncateTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	if _, err := pool.Exec(context.Background(), "TRUNCATE sessions, users CASCADE"); err != nil {
		t.Fatalf("truncate tables error = %v", err)
	}
}

// newIntegrationStore returns a session store for the test database.
func newIntegrationStore(t *testing.T, pool *pgxpool.Pool) *sessionStore {
	t.Helper()

	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store database handle error = %v", err)
		}
	})
	return newSessionStore(db)
}

// newIntegrationAuthenticator returns an authenticator bound to the test
// database.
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
			t.Errorf("Close() error = %v", err)
		}
	})
	return authenticator
}

// seedUser inserts a user and returns its id.
func seedUser(t *testing.T, pool *pgxpool.Pool, email string) string {
	t.Helper()

	id := uuid.NewString()
	_, err := pool.Exec(
		context.Background(),
		"INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)",
		id, email, "argon2id-placeholder-hash",
	)
	if err != nil {
		t.Fatalf("insert user error = %v", err)
	}
	return id
}

// seedSession inserts a session and returns its id.
func seedSession(t *testing.T, pool *pgxpool.Pool, userID, token string, createdAt, expiresAt, lastSeenAt time.Time) string {
	t.Helper()

	id := uuid.NewString()
	_, err := pool.Exec(
		context.Background(),
		`INSERT INTO sessions (id, user_id, token_hash, csrf_token_hash, expires_at, created_at, last_seen_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		id, userID, hashToken(token), hashToken("csrf-placeholder"), expiresAt, createdAt, lastSeenAt,
	)
	if err != nil {
		t.Fatalf("insert session error = %v", err)
	}
	return id
}

// readLastSeen returns the stored last_seen_at of a session.
func readLastSeen(t *testing.T, pool *pgxpool.Pool, tokenHash string) time.Time {
	t.Helper()

	var lastSeen time.Time
	err := pool.QueryRow(context.Background(), "SELECT last_seen_at FROM sessions WHERE token_hash = $1", tokenHash).Scan(&lastSeen)
	if err != nil {
		t.Fatalf("read last_seen_at error = %v", err)
	}
	return lastSeen
}

// sessionRequest builds a request carrying a signed session cookie.
//
// The cookie value uses Limen's signed format: the raw token followed by a dot
// and the base64 raw URL encoding of the HMAC-SHA256 signature of the raw token.
func sessionRequest(rawToken string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{
		Name:  sessionCookieName,
		Value: signedCookieValue(rawToken, []byte(testAuthSecret)),
	})
	return request
}

// signedCookieValue signs a raw token the way Limen does.
func signedCookieValue(rawToken string, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(rawToken))
	return rawToken + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
