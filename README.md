# Intelligent File Ingestion System

A file ingestion platform built with **Go** and **Angular**.

## Project Structure

```text
.
├── backend/    # Go application
├── frontend/   # Angular application
├── .github/    # GitHub workflows and templates
└── .opencode/  # AI agent configurations
```

## Prerequisites

- Go (version specified in `backend/go.mod`)
- Node.js 24+
- npm

## Running Locally

### Backend

```bash
cd backend
go run ./cmd
```

### Frontend

```bash
cd frontend
npm ci
npm start
```

## Testing

### Backend

```bash
cd backend
go test ./...
go vet ./...
```

### Frontend

```bash
cd frontend
npm test
npm run build
```

## Engineering Guidelines

Read the root `AGENTS.md` and the relevant application-specific `AGENTS.md` before making changes.

All implementation work should follow an approved issue, remain within its scope, and undergo independent review.

## License

[MIT](LICENSE).