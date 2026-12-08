package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"

	"github.com/thecodearcher/limen"
	credentialpassword "github.com/thecodearcher/limen/plugins/credential-password"
)

// ErrInvalidCredentials is the only credential-failure answer: unknown email and wrong password map to it alike, so responses cannot reveal whether an account exists.
// ErrLogin wraps unexpected failures whose details must not leave the process.
var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrLogin              = errors.New("login failed")
)

// Login authenticates an email and password, then creates a persistent session through LimenCore.CreateSession.
// No password or credential is ever logged or placed in an error.
func (a *Authenticator) Login(ctx context.Context, r *http.Request, w http.ResponseWriter, email, password string) (*limen.SessionResult, *limen.User, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return nil, nil, fmt.Errorf("%w: email is required", ErrInvalidInput)
	}
	if password == "" {
		return nil, nil, fmt.Errorf("%w: password is required", ErrInvalidInput)
	}

	parsed, err := mail.ParseAddress(email)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: malformed email address", ErrInvalidInput)
	}
	// Reject over-long passwords early to keep multi-kilobyte inputs out of the Argon2id hash (docs/database-design-specification.md, section 4.1).
	if len(password) > maxPasswordLength {
		return nil, nil, fmt.Errorf("%w: password must be at most %d characters", ErrInvalidInput, maxPasswordLength)
	}

	result, err := credentialpassword.Use(a.Limen).SignInWithCredentialAndPassword(ctx, parsed.Address, password)
	if err != nil {
		if isCredentialFailure(err) {
			return nil, nil, ErrInvalidCredentials
		}
		return nil, nil, fmt.Errorf("%w: authenticate: %w", ErrLogin, err)
	}

	session, err := a.bridge.createSession(ctx, r, w, &limen.AuthenticationResult{User: result.User})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: create session: %w", ErrLogin, err)
	}

	result.User.Password = nil
	return session, result.User, nil
}

// isCredentialFailure reports whether err means the credentials do not match; every variant answers identically to prevent account enumeration.
func isCredentialFailure(err error) bool {
	return errors.Is(err, credentialpassword.ErrInvalidPassword) ||
		errors.Is(err, credentialpassword.ErrInvalidCredential) ||
		errors.Is(err, credentialpassword.ErrEmailNotFound) ||
		errors.Is(err, limen.ErrRecordNotFound)
}
