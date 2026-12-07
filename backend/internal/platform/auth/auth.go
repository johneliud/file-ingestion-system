package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/thecodearcher/limen"
	sqladapter "github.com/thecodearcher/limen/adapters/sql"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/config"
)

// Authenticator wraps the configured LimenAuth instance and its database handle.
type Authenticator struct {
	*limen.Limen
	db     *sql.DB
	config *limen.Config
}

// New builds a LimenAuth instance on top of the existing pgx pool.
//
// Limen expects users.email_verified_at and sessions.metadata columns, which the
// current approved schema does not provide. Construction is safe because no
// authentication queries run yet, but authentication flows will not work until a
// follow-up issue aligns the schema.
func New(cfg config.AuthConfig, pool *pgxpool.Pool) (*Authenticator, error) {
	if pool == nil {
		return nil, errors.New("create authenticator: database pool is required")
	}

	db := stdlib.OpenDBFromPool(pool)
	limenConfig := &limen.Config{
		BaseURL:  cfg.BaseURL,
		Database: sqladapter.NewPostgreSQL(db),
		Plugins:  []limen.Plugin{},
		CLI:      &limen.CLIConfig{Enabled: false},
		Secret:   []byte(cfg.Secret),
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
	}

	instance, err := limen.New(limenConfig)
	if err != nil {
		closeErr := db.Close()
		if closeErr != nil {
			closeErr = fmt.Errorf("close authenticator database handle: %w", closeErr)
		}
		return nil, errors.Join(fmt.Errorf("create authenticator: %w", err), closeErr)
	}

	return &Authenticator{Limen: instance, db: db, config: limenConfig}, nil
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
