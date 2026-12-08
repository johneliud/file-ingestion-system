package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// IssueCSRFToken issues a synchronizer token, storing only its SHA-256 hash (never the raw token).
func (a *Authenticator) IssueCSRFToken(ctx context.Context, sessionID string) (string, error) {
	if sessionID == "" {
		return "", errors.New("issue csrf token: session id is required")
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("issue csrf token: generate token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)

	const query = `
		UPDATE sessions
		SET csrf_token_hash = $2
		WHERE id = $1
		  AND revoked_at IS NULL
		  AND expires_at > $3
		  AND last_seen_at > $4`

	now := time.Now()
	result, err := a.db.ExecContext(ctx, query, sessionID, hashToken(token), now, now.Add(-sessionIdleTimeout))
	if err != nil {
		return "", fmt.Errorf("issue csrf token: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("issue csrf token: %w", err)
	}
	if affected == 0 {
		return "", errors.New("issue csrf token: session is not active")
	}
	return token, nil
}

// ValidateCSRFToken reports whether token matches the stored hash; a mismatch is false, a missing session or storage failure is an error.
func (a *Authenticator) ValidateCSRFToken(ctx context.Context, sessionID string, token string) (bool, error) {
	if sessionID == "" {
		return false, errors.New("validate csrf token: session id is required")
	}
	if token == "" {
		return false, nil
	}

	const query = `
		SELECT csrf_token_hash
		FROM sessions
		WHERE id = $1
		  AND revoked_at IS NULL
		  AND expires_at > $2
		  AND last_seen_at > $3`

	now := time.Now()
	var stored string
	err := a.db.QueryRowContext(ctx, query, sessionID, now, now.Add(-sessionIdleTimeout)).Scan(&stored)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, errors.New("validate csrf token: session not found")
		}
		return false, fmt.Errorf("validate csrf token: %w", err)
	}

	return subtle.ConstantTimeCompare([]byte(stored), []byte(hashToken(token))) == 1, nil
}
