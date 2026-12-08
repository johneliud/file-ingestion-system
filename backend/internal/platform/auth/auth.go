package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/thecodearcher/limen"
	sqladapter "github.com/thecodearcher/limen/adapters/sql"
	credentialpassword "github.com/thecodearcher/limen/plugins/credential-password"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// Session policy approved in docs/database-design-specification.md (section 4.2).
const (
	sessionDuration              = 30 * 24 * time.Hour
	sessionIdleTimeout           = 7 * 24 * time.Hour
	sessionActivityCheckInterval = 5 * time.Minute
	sessionCookieName            = "__Host-session"
)

// Authenticator wraps the configured LimenAuth instance and its database handle.
type Authenticator struct {
	*limen.Limen
	db     *sql.DB
	config *limen.Config
	// bridge holds the core captured by the core-bridge plugin, the only way
	// to reach LimenCore.CreateSession.
	bridge *coreBridge
}

// New builds a LimenAuth instance on top of the existing pgx pool.
//
// Sessions are persisted by the custom session store, which stores token hashes
// only and keeps the approved `sessions` table unchanged. The built-in CSRF and
// origin checks are disabled because the approved synchronizer-token design is
// application-owned; no Limen HTTP handler is mounted by this package.
func New(cfg config.AuthConfig, pool *pgxpool.Pool) (*Authenticator, error) {
	if pool == nil {
		return nil, errors.New("create authenticator: database pool is required")
	}

	db := stdlib.OpenDBFromPool(pool)
	bridge := &coreBridge{}
	limenConfig := &limen.Config{
		BaseURL:  cfg.BaseURL,
		Database: sqladapter.NewPostgreSQL(db),
		// Email verification is out of scope and the approved schema has no
		// verifications table, so the core feature stays disabled.
		Email: limen.NewDefaultEmailConfig(limen.WithEmailVerification(limen.WithDisableEmailVerification())),
		// Password policy and Argon2id parameters follow
		// docs/database-design-specification.md (section 4.1): minimum 15
		// characters, no mandatory character classes, time 2, memory 19 MiB,
		// parallelism 1 (salt 16 and key 32 are plugin defaults). Registration
		// never signs the user in and never requires email verification.
		Plugins: []limen.Plugin{
			credentialpassword.New(
				credentialpassword.WithPasswordMinLength(15),
				credentialpassword.WithPasswordRequireUppercase(false),
				credentialpassword.WithPasswordRequireNumbers(false),
				credentialpassword.WithPasswordRequireSymbols(false),
				credentialpassword.WithPasswordHasherConfigOptions(
					credentialpassword.WithPasswordHasherTime(2),
					credentialpassword.WithPasswordHasherMemoryKiB(19*1024),
					credentialpassword.WithPasswordHasherParallel(1),
				),
				credentialpassword.WithAutoSignInOnSignUp(false),
				credentialpassword.WithRequireEmailVerification(false),
			),
			// The core bridge plugin captures LimenCore so login can call
			// CreateSession through Limen's official path.
			bridge,
		},
		CLI:    &limen.CLIConfig{Enabled: false},
		Secret: []byte(cfg.Secret),
		Schema: limen.NewDefaultSchemaConfig(
			limen.WithSchemaIDGenerator(uuidGenerator{}),
			limen.WithSchemaUser(
				limen.WithUserFieldPassword("password_hash"),
				limen.WithUserIncludeNameFields(false),
			),
			limen.WithSchemaSession(
				limen.WithSessionFieldToken("token_hash"),
				limen.WithSessionFieldLastAccess("last_seen_at"),
			),
		),
		Session: limen.NewDefaultSessionConfig(
			limen.WithCustomSessionStore(newSessionStore(db)),
			limen.WithSessionDuration(sessionDuration),
			limen.WithSessionUpdateAge(0),
			limen.WithSessionIdleTimeout(sessionIdleTimeout),
			limen.WithSessionActivityCheckInterval(sessionActivityCheckInterval),
			limen.WithSessionShortDuration(0),
		),
		HTTP: limen.NewDefaultHTTPConfig(
			limen.WithHTTPSessionCookieName(sessionCookieName),
			limen.WithHTTPCookiePath("/"),
			limen.WithHTTPCookieSecure(true),
			limen.WithHTTPCookieHTTPOnly(true),
			limen.WithHTTPCookieSameSite(http.SameSiteLaxMode),
			limen.WithHTTPCSRFProtection(false),
			limen.WithHTTPOriginCheck(false),
		),
	}

	instance, err := limen.New(limenConfig)
	if err != nil {
		closeErr := db.Close()
		if closeErr != nil {
			closeErr = fmt.Errorf("close authenticator database handle: %w", closeErr)
		}
		return nil, errors.Join(fmt.Errorf("create authenticator: %w", err), closeErr)
	}

	return &Authenticator{Limen: instance, db: db, config: limenConfig, bridge: bridge}, nil
}

// Close releases the database/sql handle without closing the shared pgx pool.
func (a *Authenticator) Close() error {
	if a == nil || a.db == nil {
		return nil
	}
	return a.db.Close()
}

type uuidGenerator struct{}

func (uuidGenerator) Generate(context.Context) (any, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("generate UUID: %w", err)
	}
	return id.String(), nil
}

func (uuidGenerator) GetColumnType() limen.ColumnType {
	return limen.ColumnTypeUUID
}
