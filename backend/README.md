# Backend

Go backend of the Intelligent File Ingestion System. It runs as two independent
processes:

- **API** (`cmd/api`) — HTTP service that currently exposes the health endpoints.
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

Both endpoints work without the `API-Version` request header.

## Testing

```bash
go test ./...
go test -race ./...
go vet ./...
```
