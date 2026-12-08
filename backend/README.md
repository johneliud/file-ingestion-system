# Backend

Go backend of the Intelligent File Ingestion System. It runs as two independent
processes:

- **API** (`cmd/api`) — HTTP service that exposes the health endpoints and user registration.
- **Worker** (`cmd/worker`) — background process.

## Requirements

- Go (see the `go` directive in `go.mod`)
- PostgreSQL

## Setup

1. Install the Go dependencies:

   ```bash
   go mod download
   ```

2. Create the environment file:

   ```bash
   cp .env.example .env
   ```

   The `.env` file is read from the current working directory, so run every
   command below from this directory. Environment variables that are already set
   take precedence over the values in `.env`.

3. Set `APP_ENV` and `DATABASE_URL` in `.env`. All other settings are optional
   and documented in `.env.example`.

4. Apply the database migrations (the `goose` tool is pinned in `go.mod`):

   ```bash
   go tool goose -dir migrations postgres "$DATABASE_URL" up
   ```

   Check the migration state with:

   ```bash
   go tool goose -dir migrations postgres "$DATABASE_URL" status
   ```

## Running

Build the binaries:

```bash
go build -o bin/api ./cmd/api
go build -o bin/worker ./cmd/worker
```

Start the API:

```bash
./bin/api
```

The API listens on `API_HOST:API_PORT` (`0.0.0.0:8080` by default).

Start the worker in a second terminal:

```bash
./bin/worker
```

Both processes log to stdout and shut down gracefully on `SIGINT` or `SIGTERM`.

For a quick local run without building first:

```bash
go run ./cmd/api
go run ./cmd/worker
```

Note that `go run` does not always let the program handle `SIGTERM`, so use the
built binaries when you rely on the graceful shutdown sequence.

## Health endpoints

| Endpoint         | Description                                                                    |
| ---------------- | ------------------------------------------------------------------------------ |
| `GET /health/live`  | Reports that the process is alive. Does not use the database.               |
| `GET /health/ready` | Reports readiness by checking PostgreSQL connectivity. Answers 503 when the database is unavailable. |

## API versioning

Application API requests carry their version in the `API-Version` request
header (header names are case-insensitive). Exactly one version is supported:

| Header value   | Meaning                                       |
| -------------- | --------------------------------------------- |
| `1`            | Supported. Surrounding whitespace is ignored. |

The rules:

- A missing header (including a header sent with an empty value) on any
  application API endpoint answers **400** with `{"error": "missing API version header"}`.
- Any other value answers **406** with `{"error": "unsupported API version"}`.
- The check runs before authentication, so a request without the header is
  answered 400 or 406 rather than 401.
- `/health/live` and `/health/ready` are exempt and stay reachable with no
  header at all.
- There is no URL-based versioning: no path contains a version number.

## Registration endpoint

| Endpoint           | Description                                                                 |
| ------------------ | --------------------------------------------------------------------------- |
| `POST /auth/users` | Creates a user account from `{"email": "...", "password": "..."}`. Returns 201 with `{"id", "email"}`, 422 on invalid input, 409 on a duplicate email, 500 on failure. |

## Login endpoint

| Endpoint              | Description                                                                                                                                                                              |
| --------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `POST /auth/sessions` | Authenticates `{"email": "...", "password": "..."}` and creates a session. Returns 201 with the `__Host-session` cookie set and `{"id", "email"}` (the session token travels only in the cookie), 401 `{"error": "invalid credentials"}` for any credential failure, 422 on invalid input, 500 on failure. |

## Logout endpoint

| Endpoint                       | Description                                                                                                                                                                                                       |
| ------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DELETE /auth/sessions/current` | Revokes the current session and clears the `__Host-session` cookie (`Max-Age=-1`, empty value, `Secure`, `HttpOnly`, `SameSite=Lax`, `Path=/`). Returns 204 whether or not a valid session was presented (logout is idempotent), 500 on failure. Other sessions of the same user stay valid. |

## Current user endpoint

| Endpoint | Description |
| --- | --- |
| `GET /auth/users/me` | Returns the authenticated user as `{"id", "email"}`. Requires the `__Host-session` session cookie issued by `POST /auth/sessions`; a missing, invalid, expired, or revoked session all answer 401 `{"error": "authentication required"}`. |

## Testing

```bash
go test ./...
go test -race ./...
go vet ./...
```

When `TEST_DATABASE_URL` is set, multi-package test runs should use `-p 1`
because the DB-backed packages share one test database.

### PostgreSQL integration tests

The `internal/platform/auth` and `internal/transport/http` packages contain
integration tests that need a PostgreSQL database. Point `TEST_DATABASE_URL` at
a disposable database: the tests apply the repository migrations to it and
truncate the tables they use.

```bash
TEST_DATABASE_URL="postgres://USER:PASSWORD@HOST:5432/DATABASE?sslmode=disable" \
  go test -p 1 ./internal/platform/auth ./internal/transport/http -count=1 -v
```

`-p 1` serializes the packages because they share one test database.

The integration tests are skipped when `TEST_DATABASE_URL` is not set.
