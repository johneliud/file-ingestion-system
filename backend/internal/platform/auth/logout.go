package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// ErrLogout wraps revocation failures whose details must not leave the process.
var ErrLogout = errors.New("logout failed")

// Logout revokes exactly the session carried by r; a session that cannot be validated (absent, expired, revoked) answers (false, nil), so logout stays idempotent and never reveals why validation failed.
// No token or cookie value is ever logged or placed in the returned error.
func (a *Authenticator) Logout(ctx context.Context, r *http.Request) (bool, error) {
	validated, err := a.GetSession(r)
	if err != nil {
		return false, nil
	}

	// Only this session is revoked: other sessions of the same user stay valid, and the store keeps the row for auditing.
	if err := a.RevokeSession(ctx, validated.Session.Token); err != nil {
		return false, fmt.Errorf("%w: revoke session: %w", ErrLogout, err)
	}
	return true, nil
}

// ClearSessionCookie writes the session-deletion cookie; the bridge is the only way to reach Limen's cookie manager.
func (a *Authenticator) ClearSessionCookie(w http.ResponseWriter) {
	a.bridge.ClearSessionCookie(w)
}
