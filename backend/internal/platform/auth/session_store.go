package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/thecodearcher/limen"
)

// sessionStore persists opaque sessions in the approved `sessions` table.
//
// Only the SHA-256 hash of a session token is stored. The raw token is handed
// back to Limen by Get and is never written to PostgreSQL. Column names match
// the approved schema in docs/database-design-specification.md (section 4.2).
type sessionStore struct {
	db *sql.DB
}

// newSessionStore returns a session store backed by db.
func newSessionStore(db *sql.DB) *sessionStore {
	return &sessionStore{db: db}
}

// Get loads the active session of a raw token.
//
// Unknown and revoked sessions return limen.ErrRecordNotFound. Absolute and
// inactivity expiry are enforced by Limen's session manager, not here.
func (s *sessionStore) Get(ctx context.Context, token string) (*limen.Session, error) {
	if token == "" {
		return nil, limen.ErrRecordNotFound
	}

	const query = `
		SELECT id, user_id, created_at, expires_at, last_seen_at
		FROM sessions
		WHERE token_hash = $1 AND revoked_at IS NULL`

	var (
		id         string
		userID     string
		createdAt  time.Time
		expiresAt  time.Time
		lastAccess time.Time
	)
	err := s.db.QueryRowContext(ctx, query, hashToken(token)).Scan(&id, &userID, &createdAt, &expiresAt, &lastAccess)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, limen.ErrRecordNotFound
		}
		return nil, fmt.Errorf("load session: %w", err)
	}

	return &limen.Session{
		ID:         id,
		Token:      token,
		UserID:     userID,
		CreatedAt:  createdAt,
		ExpiresAt:  expiresAt,
		LastAccess: lastAccess,
	}, nil
}

// Set persists a session, upserting by token hash.
//
// It accepts the *limen.Session form used by Limen's session manager and the
// map[limen.SchemaField]any form used when a session is created. The map form
// must carry the same fields as the session form; anything else returns a
// descriptive error. Limen's session metadata is ignored because the approved
// schema has no metadata column.
func (s *sessionStore) Set(ctx context.Context, data any) error {
	session, err := sessionFromStoreData(data)
	if err != nil {
		return err
	}

	if session.Token == "" {
		return errors.New("session store: session requires a token")
	}

	id, err := sessionID(session)
	if err != nil {
		return err
	}

	userID, ok := session.UserID.(string)
	if !ok || userID == "" {
		return errors.New("session store: session requires a user id")
	}

	csrfHash, err := placeholderCSRFHash()
	if err != nil {
		return err
	}

	const query = `
		INSERT INTO sessions (id, user_id, token_hash, csrf_token_hash, expires_at, created_at, last_seen_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (token_hash) DO UPDATE
		SET expires_at = EXCLUDED.expires_at,
		    last_seen_at = EXCLUDED.last_seen_at`

	_, err = s.db.ExecContext(ctx, query,
		id,
		userID,
		hashToken(session.Token),
		csrfHash,
		session.ExpiresAt,
		session.CreatedAt,
		session.LastAccess,
	)
	if err != nil {
		return fmt.Errorf("store session: %w", err)
	}
	return nil
}

// Delete revokes the session of a raw token. The row is kept for auditing and
// the call is idempotent.
func (s *sessionStore) Delete(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}

	const query = `UPDATE sessions SET revoked_at = now() WHERE token_hash = $1 AND revoked_at IS NULL`
	if _, err := s.db.ExecContext(ctx, query, hashToken(token)); err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	return nil
}

// DeleteByUserID revokes every active session of a user.
func (s *sessionStore) DeleteByUserID(ctx context.Context, userID any) error {
	const query = `UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`
	if _, err := s.db.ExecContext(ctx, query, userID); err != nil {
		return fmt.Errorf("revoke user sessions: %w", err)
	}
	return nil
}

// ListByUserID returns the active sessions of a user.
//
// Raw tokens are left empty because only their hashes are stored. Sessions that
// are inactivity-expired are still listed; Limen's session manager rejects them
// on validation.
func (s *sessionStore) ListByUserID(ctx context.Context, userID any) ([]limen.Session, error) {
	const query = `
		SELECT id, user_id, created_at, expires_at, last_seen_at
		FROM sessions
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
		ORDER BY created_at`

	rows, err := s.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	sessions := make([]limen.Session, 0)
	for rows.Next() {
		var (
			session    limen.Session
			createdAt  time.Time
			expiresAt  time.Time
			lastAccess time.Time
		)
		if err := rows.Scan(&session.ID, &session.UserID, &createdAt, &expiresAt, &lastAccess); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		session.CreatedAt = createdAt
		session.ExpiresAt = expiresAt
		session.LastAccess = lastAccess
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return sessions, nil
}

// sessionFromStoreData normalises the data Limen passes to Set.
func sessionFromStoreData(data any) (*limen.Session, error) {
	switch value := data.(type) {
	case *limen.Session:
		if value == nil {
			return nil, errors.New("session store: session is nil")
		}
		return value, nil
	case map[limen.SchemaField]any:
		return sessionFromFields(value)
	default:
		return nil, fmt.Errorf("session store: unsupported data type %T, want *limen.Session or map[limen.SchemaField]any", data)
	}
}

// sessionFromFields builds a session from the field-keyed payload Limen uses
// when it creates a session.
func sessionFromFields(fields map[limen.SchemaField]any) (*limen.Session, error) {
	token, ok := fields[limen.SessionSchemaTokenField].(string)
	if !ok || token == "" {
		return nil, fmt.Errorf("session store: session data requires %q", limen.SessionSchemaTokenField)
	}

	userID, ok := fields[limen.SessionSchemaUserIDField].(string)
	if !ok || userID == "" {
		return nil, fmt.Errorf("session store: session data requires %q", limen.SessionSchemaUserIDField)
	}

	createdAt, err := fieldTime(fields, limen.SessionSchemaCreatedAtField)
	if err != nil {
		return nil, err
	}
	expiresAt, err := fieldTime(fields, limen.SessionSchemaExpiresAtField)
	if err != nil {
		return nil, err
	}
	lastAccess, err := fieldTime(fields, limen.SessionSchemaLastAccessField)
	if err != nil {
		return nil, err
	}

	session := &limen.Session{
		Token:      token,
		UserID:     userID,
		CreatedAt:  createdAt,
		ExpiresAt:  expiresAt,
		LastAccess: lastAccess,
	}
	if id, ok := fields[limen.SchemaIDField].(string); ok && id != "" {
		session.ID = id
	}
	return session, nil
}

// fieldTime reads a timestamp field from a field-keyed payload.
func fieldTime(fields map[limen.SchemaField]any, field limen.SchemaField) (time.Time, error) {
	value, ok := fields[field].(time.Time)
	if !ok {
		return time.Time{}, fmt.Errorf("session store: session data requires %q", field)
	}
	return value, nil
}

// sessionID returns the session identifier, generating one when it is missing.
func sessionID(session *limen.Session) (string, error) {
	if session.ID == nil {
		return uuid.NewString(), nil
	}
	id, ok := session.ID.(string)
	if !ok || id == "" {
		return "", fmt.Errorf("session store: unsupported session id %v", session.ID)
	}
	return id, nil
}

// placeholderCSRFHash returns the hash of a random throwaway value. The raw
// value is discarded: a real CSRF token is issued by IssueCSRFToken.
func placeholderCSRFHash() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate csrf placeholder: %w", err)
	}
	return hashToken(base64.RawURLEncoding.EncodeToString(raw)), nil
}

// hashToken returns the lowercase hex SHA-256 hash of a token.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
