# Intelligent File Ingestion System

A file ingestion platform built with **Go** and **Angular**.

## Project Structure

```text
.
├── backend/    # Go application
├── frontend/   # Angular application
├── docs/       # Application documentationlication
```

## Prerequisites

- Go (version specified in `backend/go.mod`)
- Node.js 24+
- npm

## Running Locally

### Backend

The backend consists of two independently runnable processes. Start the API:

```bash
cd backend
go run ./cmd/api
```

Start the worker in a separate terminal:

```bash
cd backend
go run ./cmd/worker
```

Both processes require the `APP_ENV` and `DATABASE_URL` environment variables (a `.env` file in `backend/` is loaded automatically).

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

## License

[MIT](LICENSE).