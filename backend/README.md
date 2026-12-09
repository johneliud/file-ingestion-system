# Backend

Go backend of the Intelligent File Ingestion System. It runs as two independent
processes: the **API** (`cmd/api`) and the **worker** (`cmd/worker`).

## Prerequisites

- Go (see the `go` directive in `go.mod`)
- `goose` — already pinned as a tool dependency in `go.mod`, so `go tool goose`
  works without a separate install
- A reachable PostgreSQL server

## Configuration

Both processes read their configuration from environment variables. A `.env`
file in this directory is loaded automatically when present, but variables that
are already set in the environment take precedence. Every command below is run
from this directory.

Create your local file from the template:

```bash
cp .env.example .env
```

| Variable                  | Used by        | Default                 | Notes                                                                   |
| ------------------------- | -------------- | ----------------------- | ----------------------------------------------------------------------- |
| `APP_ENV`                 | API and worker | —                       | Required. Free-form (`local`, `test`, `production`); `production` makes the log format default to JSON. |
| `DATABASE_URL`            | API and worker | —                       | Required. PostgreSQL URL: `postgres://USER:PASSWORD@HOST:5432/DATABASE`. |
| `AUTH_SECRET`             | API            | —                       | Required. Exactly 32 bytes; generate with `openssl rand -hex 16`.       |
| `AUTH_BASE_URL`           | API            | `http://localhost:8080` | Absolute `http`/`https` URL with a host.                                |
| `API_HOST`                | API            | `0.0.0.0`               | Must not be empty.                                                      |
| `API_PORT`                | API            | `8080`                  | Integer between 1024 and 65535.                                         |
| `API_READ_HEADER_TIMEOUT` | API            | `5s`                    | Positive Go duration.                                                   |
| `API_IDLE_TIMEOUT`        | API            | `2m`                    | Positive Go duration.                                                   |
| `API_SHUTDOWN_TIMEOUT`    | API            | `30s`                   | Positive Go duration.                                                   |
| `WORKER_CONCURRENCY`      | Worker         | `1`                     | Integer greater than zero.                                              |
| `LOG_LEVEL`               | API and worker | `INFO`                  | One of `DEBUG`, `INFO`, `WARN`, `ERROR`.                                |
| `LOG_FORMAT`              | API and worker | `text`                  | One of `text` or `json`.                                                |

Never commit real values — `.env` is git-ignored; use placeholders such as
`postgres://USER:PASSWORD@HOST:5432/DATABASE` in any command you share.

## Database

Create the database named in `DATABASE_URL` before starting either process —
both fail to start when the database is missing or unreachable:

```bash
createdb DATABASE_NAME
```

(`psql -c 'CREATE DATABASE DATABASE_NAME;'` works equally well.)

Apply the migrations, then check their state:

```bash
go tool goose -dir migrations postgres "$DATABASE_URL" up
go tool goose -dir migrations postgres "$DATABASE_URL" status
```

Roll back the most recent migration with:

```bash
go tool goose -dir migrations postgres "$DATABASE_URL" down
```

## Running

Start the API (it listens on `API_HOST:API_PORT`, `0.0.0.0:8080` by default):

```bash
go run ./cmd/api
```

Start the worker in a second terminal:

```bash
go run ./cmd/worker
```

### Health endpoints

| Endpoint         | Description                                                                        |
| ---------------- | ---------------------------------------------------------------------------------- |
| `GET /health/live`  | Reports the process is alive. Does not use the database.                        |
| `GET /health/ready` | Reports readiness by checking PostgreSQL connectivity. 503 when it is unavailable. |

Use them to verify a run:

```bash
curl http://localhost:8080/health/live
curl http://localhost:8080/health/ready
```

## Tests

```bash
go test ./...
go test -race ./...
go vet ./...
gofmt -l .   # prints nothing when every file is formatted
```

### PostgreSQL integration tests

`internal/platform/auth` and `internal/transport/http` contain integration
tests that need a PostgreSQL database. The database must already exist; the
tests apply the repository migrations to it and truncate the tables they use.

```bash
TEST_DATABASE_URL="postgres://USER:PASSWORD@HOST:5432/DATABASE?sslmode=disable" \
  go test -p 1 ./internal/platform/auth ./internal/transport/http -count=1 -v
```

`-p 1` serializes the packages because they share one test database, and
`-count=1` disables the test cache. These tests are skipped when
`TEST_DATABASE_URL` is not set.

## Related documentation

- Routes, API versioning and cookie behaviour: `internal/transport/http/`.
- Schema: `migrations/` and `docs/database-design-specification.md`.