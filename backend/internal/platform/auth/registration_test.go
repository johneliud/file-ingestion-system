package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const registrationPassword = "correct horse battery staple"

func TestRegisterCreatesUser(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	ctx := context.Background()

	user, err := authenticator.Register(ctx, "  New.User@Example.com  ", registrationPassword)
	if err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if user.ID == nil || user.ID == "" {
		t.Fatal("Register() user id is empty")
	}
	if user.Email != "new.user@example.com" {
		t.Errorf("Register() email = %q, want %q", user.Email, "new.user@example.com")
	}
	if user.Password != nil {
		t.Error("Register() returned a password, want none")
	}

	var storedEmail, passwordHash string
	err = pool.QueryRow(ctx, "SELECT email, password_hash FROM users WHERE id = $1", user.ID).
		Scan(&storedEmail, &passwordHash)
	if err != nil {
		t.Fatalf("read stored user error = %v", err)
	}
	if storedEmail != "new.user@example.com" {
		t.Errorf("stored email = %q, want lowercased address", storedEmail)
	}
	if passwordHash == "" {
		t.Fatal("password_hash is empty")
	}
	if strings.Contains(passwordHash, registrationPassword) {
		t.Error("password_hash contains the raw password")
	}
	// Argon2id with the approved parameters (time 2, memory 19 MiB,
	// parallelism 1) per docs/database-design-specification.md section 4.1.
	if !strings.Contains(passwordHash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("password_hash = %q, want the approved Argon2id parameters", passwordHash)
	}

	var sessions int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatalf("count sessions error = %v", err)
	}
	if sessions != 0 {
		t.Errorf("sessions = %d, want 0 (registration must not issue a session)", sessions)
	}
}

func TestRegisterRejectsDuplicateEmailCaseInsensitively(t *testing.T) {
	pool := newIntegrationPool(t)
	authenticator := newIntegrationAuthenticator(t, pool)
	ctx := context.Background()

	if _, err := authenticator.Register(ctx, "duplicate@example.com", registrationPassword); err != nil {
		t.Fatalf("first Register() error = %v", err)
	}

	_, err := authenticator.Register(ctx, "DUPlicate@Example.com", registrationPassword)
	if !errors.Is(err, ErrDuplicateEmail) {
		t.Fatalf("second Register() error = %v, want %v", err, ErrDuplicateEmail)
	}
	if errors.Is(err, ErrRegistration) {
		t.Errorf("second Register() error = %v, must not be a generic registration failure", err)
	}
}

func TestRegisterRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name     string
		email    string
		password string
	}{
		{name: "empty email", email: "", password: registrationPassword},
		{name: "blank email", email: "   ", password: registrationPassword},
		{name: "empty password", email: "user@example.com", password: ""},
		{name: "malformed email", email: "not-an-email", password: registrationPassword},
		{name: "short password", email: "user@example.com", password: strings.Repeat("a", 14)},
		{name: "over-long password", email: "user@example.com", password: strings.Repeat("a", 129)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pool := newIntegrationPool(t)
			authenticator := newIntegrationAuthenticator(t, pool)

			user, err := authenticator.Register(context.Background(), test.email, test.password)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("Register() error = %v, want %v", err, ErrInvalidInput)
			}
			if user != nil {
				t.Errorf("Register() user = %v, want nil", user)
			}
		})
	}
}
