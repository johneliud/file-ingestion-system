
# Backend Agent Instructions

## 1. Scope

These instructions apply to all work under `backend/`.

The backend is responsible for the Go API, background worker, persistence, authentication, document processing, and integrations.

Follow the root `AGENTS.md` for project-wide requirements, milestone workflow, collaboration, Git operations, and review expectations.

Feature requirements and acceptance criteria must come from the relevant approved GitHub issue and project specifications. Do not duplicate feature specifications here.

## 2. Project Structure

Go module:

`github.com/johneliud/file-ingestion-system/backend`

Entrypoints:

- `cmd/api/main.go` — HTTP API.
- `cmd/worker/main.go` — background worker.

Inspect the existing package structure before making changes. Follow established boundaries and conventions. Do not reorganize packages without a concrete reason.

## 3. Go Standards

- Follow idiomatic Go conventions.
- Keep functions focused and readable.
- Prefer explicit dependencies and dependency injection where appropriate.
- Handle and wrap errors with useful context.
- Avoid ignored errors, unnecessary abstractions, and global mutable state.
- Document exported identifiers.
- Use `gofmt` on changed Go files.
- Prefer standard-library functionality where appropriate.
- Reuse mature, suitable libraries rather than reinventing complex functionality.

## 4. Configuration and Lifecycle

- Follow the existing configuration conventions.
- Use the approved `godotenv` approach for local environment configuration.
- Validate required configuration at startup.
- Never hardcode secrets or environment-specific values.
- Handle startup failures explicitly.
- Shut down servers, workers, and other resources gracefully.

## 5. HTTP API Conventions

- Use resource-oriented endpoints.
- Follow the established API version header.
- Do not introduce URL-based version prefixes such as `/api/v1`.
- Keep health endpoints unversioned.
- Use appropriate HTTP methods and status codes.
- Keep handlers focused on HTTP concerns; place business logic in the appropriate application or service layer.
- Validate client input and return consistent error responses.
- Never expose internal errors, stack traces, or sensitive information.

## 6. Testing

- Add or update tests for changed behavior.
- Cover success paths, failure paths, and relevant boundary cases.
- Test authorization boundaries where applicable.
- Prefer meaningful assertions over implementation-detail tests.
- Use isolated test resources; never run tests against production data or an ordinary development database.
- Keep tests deterministic and clean up resources created by tests.

Run relevant checks from the backend module:

- `go test ./...`
- `go vet ./...`

Run additional checks required by the assigned issue.

Do not claim checks passed unless they were actually executed.

## 7. Security and Maintainability

- Treat external input as untrusted.
- Do not weaken existing security controls to make implementation easier.
- Avoid logging credentials, tokens, private document contents, or other sensitive information.
- Use context cancellation and timeouts for operations that may block.
- Keep dependencies focused and justified.
- Avoid unrelated refactoring.
- Do not introduce functionality outside the assigned issue.

## 8. Documentation and Handoff

Update documentation when an approved change affects backend setup, configuration, API behavior, or operational procedures.

Before requesting review, provide a concise handoff containing:

- What was implemented.
- Important files changed.
- Database, configuration, or dependency changes, if any.
- Tests and checks actually executed.
- Known limitations or unresolved concerns.

Reference the relevant GitHub issue.
