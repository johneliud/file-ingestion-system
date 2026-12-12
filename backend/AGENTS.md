# Backend Agent Instructions

Applies to all work under `backend/` (`github.com/johneliud/file-ingestion-system/backend`). Follows the root `AGENTS.md`-do not restate project-wide workflow, Git, security, or review rules here.

## Structure & Entrypoints
- Entrypoints: `cmd/api/main.go` (HTTP API) and `cmd/worker/main.go` (background worker).
- Inspect existing packages and follow established boundaries; do not reorganize packages without a concrete reason.

## Go, Config & HTTP
- Follow idiomatic Go, `gofmt`, standard-library-first habits, explicit dependencies, and error wrapping with context; avoid ignored errors, global mutable state, and undocumented exported identifiers.
- Use `godotenv` for local config, validate required config at startup, never hardcode secrets/env values, handle startup failures explicitly, and shut down servers/workers gracefully.
- Keep HTTP handlers thin (delegate business logic to service/application layers), validate input, return consistent error responses, and keep health endpoints unversioned.

## Testing & Handoff
- Run module checks (`go test ./...`, `go vet ./...`, `golangci-lint run ./...` (v2.16.0, configured by `.golangci.yml`)) using isolated test resources and proper cleanup-never against production or ordinary dev databases.
- Reference the GitHub issue in the handoff and summarize: what was implemented, files changed, DB/config/dependency changes, tests/checks run (with results), and known limitations.