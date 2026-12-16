# Backend Agent Instructions

Applies to all work under `backend/` (`github.com/johneliud/file-ingestion-system/backend`). Follows the root `AGENTS.md`; do not restate project-wide workflow, Git, security, or review rules here.

## Structure & Entrypoints
- Entrypoints: `cmd/api/main.go` (HTTP API) and `cmd/worker/main.go` (background worker).
- Inspect existing packages and follow established boundaries; do not reorganize packages without a concrete reason.

## Go, Config & HTTP
- Follow idiomatic Go, `gofmt`, standard-library-first habits, explicit dependencies, and error wrapping with context; avoid global mutable state and undocumented exported identifiers.
- Use `godotenv` for local config, validate required config at startup, handle startup failures explicitly, and shut down servers and workers gracefully.
- Keep HTTP handlers thin (delegate business logic to service/application layers), validate input, and return consistent error responses.

## Testing & Handoff
- Run module checks (`go test ./...`, `go vet ./...`, `golangci-lint v2.16.0 via .golangci.yml`) using isolated test resources and proper cleanup; ensure local `.env` or `godotenv` settings never point test runs at shared or production databases.
- Follow the root handoff format, referencing the GitHub issue and explicitly calling out any database, configuration, or dependency changes.