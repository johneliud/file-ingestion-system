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

// ErrDuplicateEmail and ErrInvalidInput carry client-safe messages; ErrRegistration wraps internal details that must not leave the process.
var (
	ErrDuplicateEmail = errors.New("email already exists")
	ErrInvalidInput   = errors.New("invalid registration input")
	ErrRegistration   = errors.New("registration failed")
)

// maxPasswordLength is the password upper bound from docs/database-design-specification.md (section 4.1); the plugin enforces none, so it is applied here.
const maxPasswordLength = 128

// Register creates a user account; the credential-password plugin hashes the password with Argon2id and never returns it.
func (a *Authenticator) Register(ctx context.Context, email, password string) (*limen.User, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return nil, fmt.Errorf("%w: email is required", ErrInvalidInput)
	}
	if password == "" {
		return nil, fmt.Errorf("%w: password is required", ErrInvalidInput)
	}

	parsed, err := mail.ParseAddress(email)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed email address", ErrInvalidInput)
	}
	if len(password) > maxPasswordLength {
		return nil, fmt.Errorf("%w: password must be at most %d characters", ErrInvalidInput, maxPasswordLength)
	}

	result, err := credentialpassword.Use(a.Limen).SignUpWithCredentialAndPassword(ctx, &limen.User{
		Email:    parsed.Address,
		Password: &password,
	}, nil)
	if err != nil {
		return nil, mapRegistrationError(err)
	}

	result.User.Password = nil
	return result.User, nil
}

// mapRegistrationError classifies plugin failures so internal details never reach a client.
func mapRegistrationError(err error) error {
	if errors.Is(err, credentialpassword.ErrEmailAlreadyExists) {
		return ErrDuplicateEmail
	}

	var limenErr *limen.LimenError
	if errors.As(err, &limenErr) && limenErr.Status() == http.StatusUnprocessableEntity {
		return fmt.Errorf("%w: %s", ErrInvalidInput, limenErr.Error())
	}
	return fmt.Errorf("%w: %w", ErrRegistration, err)
}
