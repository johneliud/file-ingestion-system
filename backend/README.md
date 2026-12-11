# Backend

Go backend of the Intelligent File Ingestion System. It runs as two independent
processes: the **API** (`cmd/api`) and the **worker** (`cmd/worker`).

## Prerequisites

- Go (see the `go` directive in `go.mod`)
- `goose` — already pinned as a tool dependency in `go.mod`, so `go tool goose`
  works without a separate install
- A reachable PostgreSQL server
- Docker with the Compose plugin — for local MinIO (see
  [Object storage](#object-storage))

## Configuration

Both processes read their configuration from environment variables. A `.env`
file in this directory is loaded automatically when present, but variables that
are already set in the environment take precedence. Every command below is run
from this directory.

Create your local file from the template:

```bash
cp .env.example .env
```

| Variable                    | Used by        | Default                 | Notes                                                                   |
| --------------------------- | -------------- | ----------------------- | ----------------------------------------------------------------------- |
| `APP_ENV`                   | API and worker | —                       | Required. Free-form (`local`, `test`, `production`); `production` makes the log format default to JSON. |
| `DATABASE_URL`              | API and worker | —                       | Required. PostgreSQL URL: `postgres://USER:PASSWORD@HOST:5432/DATABASE`. |
| `AUTH_SECRET`               | API            | —                       | Required. Exactly 32 bytes; generate with `openssl rand -hex 16`.       |
| `AUTH_BASE_URL`             | API            | `http://localhost:8080` | Absolute `http`/`https` URL with a host.                                |
| `STORAGE_ENDPOINT`          | API, worker    | —                       | Required for the API process. Host and port without a scheme, for example `127.0.0.1:9000`. The worker requires it only when at least one `STORAGE_*` variable is set. |
| `STORAGE_ACCESS_KEY`        | API, worker    | —                       | Required for the API process. Access key id; no default. The worker requires it only when at least one `STORAGE_*` variable is set. |
| `STORAGE_SECRET_KEY`        | API, worker    | —                       | Required for the API process. Secret access key; no default. The worker requires it only when at least one `STORAGE_*` variable is set. |
| `STORAGE_BUCKET`            | API, worker    | —                       | Required for the API process. Private bucket for uploads. The worker requires it only when at least one `STORAGE_*` variable is set. |
| `STORAGE_USE_SSL`           | API, worker    | `false`                 | `true` or `false`; use `true` for HTTPS endpoints.                      |
| `STORAGE_MAX_UPLOAD_BYTES`  | API, worker    | `26214400`              | Positive number of bytes (25 MiB); larger uploads are rejected.         |
| `STORAGE_UPLOAD_STALE_AFTER`| API, worker    | `10m`                   | Positive Go duration after which an unfinished upload is recovered.     |
| `API_HOST`                  | API            | `0.0.0.0`               | Must not be empty.                                                      |
| `API_PORT`                  | API            | `8080`                  | Integer between 1024 and 65535.                                         |
| `API_READ_HEADER_TIMEOUT`   | API            | `5s`                    | Positive Go duration.                                                   |
| `API_IDLE_TIMEOUT`          | API            | `2m`                    | Positive Go duration.                                                   |
| `API_SHUTDOWN_TIMEOUT`      | API            | `30s`                   | Positive Go duration.                                                   |
| `WORKER_CONCURRENCY`        | Worker         | `1`                     | Integer greater than zero.                                              |
| `LOG_LEVEL`                 | API and worker | `INFO`                  | One of `DEBUG`, `INFO`, `WARN`, `ERROR`.                                |
| `LOG_FORMAT`                | API and worker | `text`                  | One of `text` or `json`.                                                |

Never commit real values — `.env` is git-ignored; use placeholders such as
`postgres://USER:PASSWORD@HOST:5432/DATABASE` in any command you share.

## Object storage

Uploads are stored in an S3-compatible object store. Locally this is MinIO,
started from the repository root with:

```bash
docker compose up -d
```

Stop it with `docker compose down`, or `docker compose down -v` to also remove the
stored data.

That command starts a single MinIO service (S3 API on `127.0.0.1:9000`, web
console on `http://localhost:9001`), creates the private bucket `documents`, and
uses the root credentials `minioadmin` / `minioadmin` by default. The credentials
and bucket name can be overridden in a root `.env` file
(`STORAGE_ACCESS_KEY`, `STORAGE_SECRET_KEY`, `STORAGE_BUCKET`); mirror any change
in `backend/.env` so both processes reach the same instance.

The container images are elestio builds of MinIO OSS, because MinIO no longer
publishes container images for the community edition. The bundled `mc` client
creates the private bucket, so no separate tooling is needed; review the images
before upgrading them.

The matching backend configuration, already present in `.env.example`, is:

```bash
STORAGE_ENDPOINT=127.0.0.1:9000
STORAGE_ACCESS_KEY=minioadmin
STORAGE_SECRET_KEY=minioadmin
STORAGE_BUCKET=documents
STORAGE_USE_SSL=false
```

The API process requires all four `STORAGE_*` values above and fails startup with
a clear error when any is missing or malformed. The worker process does not
require them: with no storage variable set it starts without storage, and with a
partial configuration it fails with the same "is required" errors so a
half-configured deployment is never accepted silently.

### Storage adapter

Objects are read and written through the `ObjectStorage` interface in
`internal/platform/storage`, which carries no vendor types so the production S3
adapter can replace the local one without touching callers. The MinIO
implementation is `storage.NewMinioStore(config.StorageConfig)`.

`Put` streams directly to the store and never buffers a whole object: the SDK
uploads bounded parts, so an upload of any size holds at most one part buffer
(16 MiB by default, derived from `STORAGE_MAX_UPLOAD_BYTES`) plus its signing
buffers. A caller that does not know the length of a stream passes
`storage.UnknownSize`; a stream longer than `STORAGE_MAX_UPLOAD_BYTES` aborts the
upload and leaves no object behind. `Delete` is idempotent, so removing an
object that is already absent succeeds.

The adapter never logs credentials, object content, or object keys.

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

`internal/platform/database` contains a migration integration test that
applies and rolls back a migration. It creates its own database on the same
server and drops it afterwards, so the role in `TEST_DATABASE_URL` needs
`CREATE DATABASE` rights; the test database named in `TEST_DATABASE_URL` must
still exist because it is the maintenance database used to create it.

### Storage-backed tests

Any test that reaches the object store expects the same storage configuration
the API process uses. Start local MinIO first and export the variables from
[Object storage](#object-storage) for the run:

```bash
STORAGE_ENDPOINT=127.0.0.1:9000 \
STORAGE_ACCESS_KEY=minioadmin \
STORAGE_SECRET_KEY=minioadmin \
STORAGE_BUCKET=documents \
  go test -p 1 ./internal/platform/storage -count=1 -v
```

`internal/platform/storage` contains the object-storage tests. They split into:

- Unit tests that run without MinIO and cover the `ObjectStorage` contract
  against an in-memory fake, the size-limiting reader, and the validation the
  adapter performs before it contacts the store.
- Integration tests against a real MinIO that cover put/get/delete/exists,
  unknown-size streaming over several parts, the aborted oversized upload,
  idempotent deletes, and context cancellation and deadlines.

The CI backend job also runs a
MinIO service container on `127.0.0.1:9000` with `STORAGE_USE_SSL=false`, but the
workflow file stores no credentials: the MinIO credentials come from the
`STORAGE_ACCESS_KEY` and `STORAGE_SECRET_KEY` repository secrets, the bucket name
from the `STORAGE_BUCKET` repository variable, and the test database password
from the `TEST_DATABASE_PASSWORD` secret. CI does not create the bucket — the
storage-backed tests create it themselves when it is absent.

The integration tests use a unique key prefix per run and delete every object
they create, including the objects of an aborted upload. The CI test step runs
`go test -p 1 ./... -race` because the
integration tests share one test database. `STORAGE_MAX_UPLOAD_BYTES` and
`STORAGE_UPLOAD_STALE_AFTER` fall back to their defaults and do not need to be
exported; the multi-part streaming test skips itself when
`STORAGE_MAX_UPLOAD_BYTES` is set below one part.

## Related documentation

- Routes, API versioning and cookie behaviour: `internal/transport/http/`.
- Schema: `migrations/` and `docs/database-design-specification.md`.