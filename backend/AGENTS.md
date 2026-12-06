
# Backend Engineering Guidelines

## 1. Technology

The backend uses Go.

The Go module is located in this directory:

`github.com/johneliud/file-ingestion-system/backend`

The current application entry points are:

`cmd/api/main.go` — API process
`cmd/worker/main.go` — worker process

Do not move or restructure the entry points without approval.

## 2. Go Practices

- Follow standard Go conventions and idioms.
- Format Go code using `gofmt`.
- Prefer the standard library when it adequately solves the problem.
- Keep functions focused and understandable.
- Return errors explicitly and handle them appropriately.
- Wrap errors with useful context where appropriate.
- Avoid unnecessary interfaces and abstractions.
- Do not introduce global mutable state without justification.
- Use context.Context appropriately for operations involving cancellation, deadlines, or request lifecycles.
- Avoid goroutines unless concurrency is required.

## 3. Dependencies

Before introducing a third-party package:

1. Explain the problem it solves.
2. Explain why the standard library or existing dependencies are insufficient.
3. Describe relevant alternatives.
4. Wait for project owner approval.

Do not independently upgrade or replace dependencies.

## 4. Testing

- Use Go's standard testing package unless an approved alternative exists.
- Test behaviour, including relevant failure cases.
- Keep tests deterministic.
- Avoid tests that depend on external services unless explicitly required.
- Run `go test ./...` from the backend directory.
- Run `go vet ./...` when appropriate.
- Run `gofmt` on modified Go files.

## 5. Scope

Only modify `backend/**` unless the project owner explicitly authorizes otherwise.

Follow the shared-file approval policy in the root `AGENTS.md`.

Do not independently introduce database access, HTTP frameworks, background workers, message brokers, storage integrations, or external service clients.

Implement only the functionality defined by the assigned issue.
