# Frontend

Angular application of the Intelligent File Ingestion System. This document covers setup and
configuration only, getting a new developer from a fresh clone to a running system. For anything
backend-side (database, migrations, API/worker processes), see [`../backend/README.md`](../backend/README.md).

## Prerequisites

- **Node.js 24+** (see the root `README.md`) and **npm** (`package.json` pins
  `packageManager: npm@11.13.0`).
- Go and PostgreSQL are only needed for the end-to-end suite: setup for those lives in
  `../backend/README.md`.

## Install

From `frontend/`:

```bash
npm install
```

## Environment configuration

`.env` (gitignored) is the single source of the public build-time configuration. Copy the template
and edit it:

```bash
cp .env.example .env
```

`npm run generate:env` (`scripts/generate-env.mts`) parses `.env` and rewrites both
`src/environments/environment.ts` (used by the production build) and
`src/environments/environment.development.ts` (used by the development build and the unit tests),
which is why builds and tests see the same values.

| Key                | Default                 | Meaning                                                           |
| ------------------ | ----------------------- | ----------------------------------------------------------------- |
| `API_BASE_URL`     | `''`                    | Origin of the API; empty keeps requests same-origin               |
| `API_PROXY_TARGET` | `http://localhost:8080` | Where the dev server proxies `/auth`, `/documents`, and `/health` |

Parser notes:

- Values may be quoted and an inline `#` starts a comment, the parser strips both, so plain
  `KEY=VALUE` lines are safest.
- With no `.env` the documented defaults apply (`apiBaseUrl: ''`, same-origin).
- These values are bundled into the browser or read by build tooling, so they are public: never put
  secrets in `.env`.
- A change to `.env` takes effect on the next `npm run generate:env` (and, for the proxy, requires
  a dev-server restart).

Both generated modules are gitignored, so a fresh checkout does not have them: run
`npm run generate:env` once before invoking raw `ng` commands, or always go through the npm
scripts: `prebuild`, `pretest` and `prestart` run `generate:env` before `build`, `test` and
`start`.

### Dev proxy

The dev server proxies `/auth`, `/documents`, and `/health` to `API_PROXY_TARGET` (`proxy.conf.js`),
so the browser only ever talks to the dev-server origin and the backend address lives in exactly one
place. The `/documents` entry also covers the `/documents/events` Server-Sent Events stream: the proxy
forwards its body byte by byte and flushes the response head as soon as it arrives, because an event
stream writes no body byte until its first heartbeat, so heartbeats and events reach the browser
without buffering.
Production is same-origin as well; `API_BASE_URL` therefore stays empty by default, and that key is
the single place to change it if the API is ever served from another origin.

## Development server

```bash
npm start   # ng serve → http://localhost:4200/
```

The proxy only serves the application; the backend must be running for `/auth` and `/documents` to
answer (see `../backend/README.md` for `go run ./cmd/api`).

## Document uploads

The dashboard accepts one PDF per upload, up to 25 MB (25 MiB). Browser checks reject other file
types and oversized selections before sending a request, while the backend remains authoritative
for content and size validation. The file input uses `accept=".pdf,application/pdf"`; selecting a
file does not upload it until **Upload PDF** is activated.

`DocumentsService` sends `API-Version: 1` and session cookies on every document request. Uploads use
`POST /documents` with the multipart field `file` and the current `X-CSRF-Token`. A rejected CSRF
token is refreshed and retried once through the existing authentication flow. A 401 response runs
the existing session revalidation and expiry handling instead of becoming a generic upload error.

The progress indicator represents client transfer progress only, not extraction or summarization.
A successful upload is announced through the notification region and followed by `GET /documents`
to refresh document state. Invalid selections, validation responses, session failures, server
failures, and network failures have visible error states.

## Dashboard and document library

The dashboard (`/dashboard`) shows an overview derived from `GET /documents`: total, uploaded,
pending, processing, completed, and failed counts, plus the upload form, a link to the library,
and the signed-in identity. It handles loading and error states with retry, and reflects the
shared `DocumentsService` state after an upload refresh.

The **Library** route (`/library`) lists all active documents for the authenticated user with
filename, format, size, upload date, upload status, processing status, and a link to document
details. It handles loading, empty, success, and error states with retry. Non-PDF documents in
`pending` processing status display a note that processing is not available for that format in
Phase 1 rather than implying active work. The library is reachable from the main navigation and
from the dashboard overview. On narrow screens each document is shown as a stacked card with the
same fields instead of a table, so nothing overflows the page.

## Document details and summary

The document details route (`/documents/:id`) loads a document owned by the authenticated user
with `GET /documents/{id}` and renders metadata (filename, format, size, upload date, completion
date, and SHA-256), the three lifecycle states shown separately (upload, processing, deletion),
a processing stage tracker derived from `upload_status` and `processing_status` that reaches the
approved stages Uploading, Extracting, Summarizing, Completed, and Failed without inventing any
percentages or timers, and the safe `processing_error` message for a failed document. Completed
documents read `GET /documents/{id}/summary` and render the five structured sections (overview,
key points, important findings, conclusions, notable details) with a per-section empty state, a
missing-summary empty state when the backend answers `404`, loading and server error states with
retry, and a **Download .txt** action. The download calls `GET /documents/{id}/summary/download`,
reads the `Content-Disposition` filename, and saves the returned `text/plain` body on the client.

`DocumentsService` sends `API-Version: 1` and the session cookie on the detail, summary, and
download requests and reuses the existing session handling: a `401` runs the shared
revalidation and expiry path, while a `404` or `403` on a summary read is treated as "no summary
available" without disclosing whether the document exists. The backend stays authoritative for
every state; the client never fabricates progress or lifecycle values.

## Live document updates

The dashboard, the library, and the document details view read the one `DocumentsService` state, and
the shell (`App`) opens one `GET /documents/events` stream for a signed-in session, so no route owns
a second lifecycle state machine.

Because `EventSource` cannot send the mandatory `API-Version` header, `DocumentsLiveService` opens
the stream with `fetch` instead: `API-Version: 1`, `Accept: text/event-stream`, `credentials:
'include'` for the session cookie, and an `AbortController` for cleanup. The explicit parser reads
`event:`, multi-line `data:`, blank-line dispatch, and comment lines, so `: heartbeat` and unknown
fields never reach the application, and a payload that is not the safe document view is dropped
instead of applied.

Every connection opens with an authoritative `GET /documents` read before the first event is
applied, and the same read happens again after every reconnect. A streamed event only wins while
its `updated_at` is strictly newer than the entry already held, so a missed, duplicated, or
out-of-order event can never replace newer authoritative state, while the authoritative read always
wins. A processing outcome the baseline read did not yet hold is announced once through the
existing notification region.

- Reconnect: 1 s, then doubling (2 s, 4 s, 8 s, 16 s) up to a 30 s bound.
- Polling fallback: after three consecutive failed connection attempts the client falls back to the
  same authoritative `GET /documents` read every 5 s, and it keeps retrying the stream on the bound
  schedule above, so it returns to the stream as soon as one opens again.
- Cleanup: the stream, the reconnect wait, and the fallback are released on logout, on a 401 (the
  shared session revalidation and expiry handling), on service destruction, and whenever the shell
  is destroyed. A hidden document releases the connection and reconciles again when the tab returns.

`liveStatus` (`idle`, `connecting`, `live`, `polling`) is rendered as a small status line under the
dashboard and library headings, with `role="status"` on the same pattern the loading states use, so a
visitor can see when the fallback is in charge. Nothing here invents progress: the backend stays the
source of truth, and a status the database does not hold is never displayed.

## Production build

```bash
npm run build   # production build into dist/frontend
```

## Tests

### Unit tests

```bash
npm test                              # Angular CLI unit-test builder (Vitest), watch mode by default in TTY
npm test -- --watch=false             # single run
```

These do not need the backend.

### End-to-end tests (Playwright)

`playwright.config.ts` runs the real stack: it spawns the backend (`go run ./cmd/api` from
`../backend`, pointed at the test database) and the dev server (`npm start -- --port E2E_WEB_PORT`),
so browser requests travel through the same proxy configuration a developer uses. No
authentication behaviour is mocked in any spec. The spawned backend's `AUTH_BASE_URL` is set to the
dev-server origin, because registration and sign-in run before a session exists and the backend
guards them by their `Origin` header.

One-time setup (chromium, plus the migrations on the test database):

```bash
npx playwright install chromium
cd ../backend && go tool goose -dir migrations postgres "$TEST_DATABASE_URL" up
```

Create the test database first if it does not exist, see `../backend/README.md`.

Run from `frontend/`:

```bash
TEST_DATABASE_URL=postgres://USER:PASSWORD@localhost:5432/files_ingestion_test?sslmode=disable \
  npx playwright test --reporter=line
```

Credentials and addresses come from the environment only; nothing is committed.

| Variable             | Default                                    | Meaning                                                      |
| -------------------- | ------------------------------------------ | ------------------------------------------------------------ |
| `TEST_DATABASE_URL`  | - (required; falls back to `DATABASE_URL`) | Test database the spawned backend runs against               |
| `AUTH_SECRET`        | `e2e-playwright-auth-secret-00001`         | 32-byte test fixture in `playwright.config.ts`, not a secret |
| `E2E_API_PORT`       | `8080`                                     | Port the spawned backend listens on                          |
| `E2E_WEB_PORT`       | `4300`                                     | Port the spawned dev server listens on                       |
| `STORAGE_ENDPOINT`   | `127.0.0.1:9000`                           | S3 endpoint of the local MinIO, no scheme                    |
| `STORAGE_ACCESS_KEY` | `minioadmin`                               | Access key id, the MinIO root user                           |
| `STORAGE_SECRET_KEY` | `minioadmin`                               | Secret access key, the MinIO root password                   |
| `STORAGE_BUCKET`     | `documents`                                | Private bucket the `minio-init` container creates            |
| `STORAGE_USE_SSL`    | `false`                                    | `false` while the local MinIO serves plain HTTP              |

The config fails fast when no test database URL is set, and the spawned backend fails fast
(`STORAGE_ENDPOINT is required`) when the four required storage values are missing. Start the local
MinIO once with `docker compose up -d` at the repository root and keep the defaults it ships with:
the root compose file reads `STORAGE_ACCESS_KEY`, `STORAGE_SECRET_KEY` and `STORAGE_BUCKET` for the
MinIO root credentials and the bucket it creates, so the values above match the container. Set
`STORAGE_USE_SSL=true` only when the endpoint speaks HTTPS.

The specs (`e2e/auth.spec.ts`, `e2e/security.spec.ts`, `e2e/a11y.spec.ts`,
`e2e/upload.spec.ts`, `e2e/library.spec.ts`, `e2e/document-details.spec.ts`, and
`e2e/document-live.spec.ts`, plus `e2e/helpers.ts`, all tracked in git) each
register a fresh account whose address carries a `crypto.randomUUID()` suffix, so the suite is
re-runnable against the same database. The upload spec covers success, PDF-only and size
validation, keyboard submission, and session expiry at desktop and mobile widths. Its screenshots
are written to `../artifacts/screenshots/issue-093/implementation/`. The library spec covers the
dashboard overview, the empty and populated library, the transition into document details, and a
failed load with retry at both widths; its screenshots are written to
`../artifacts/screenshots/issue-094/implementation/`. The document details spec seeds completed,
pending, non-PDF pending, failed-processing, failed-upload, missing-summary, and refused-not-found
records directly in the test database, drives detail through the library the way a user does,
verifies the `.txt` download filename, and checks that no screen overflows horizontally; its
screenshots are written to `../artifacts/screenshots/issue-095/implementation/`. The live updates
spec registers an account, seeds one document directly in the test database, and then changes the
persisted state with `psql` while the library stays open, so it asserts that the row updates through
the stream without a reload, that blocking the stream falls back to the bounded polling read, that
expiring the session releases the stream, and that a hidden tab reconnects and reconciles on return;
its screenshots are written to `../artifacts/screenshots/issue-096/implementation/`. To verify
manually, start the dev server, sign in, and open `/dashboard`, `/library`, and a
`/documents/:id` detail page at desktop and mobile widths.

## Commands

| Command                                  | Purpose                                                          |
| ---------------------------------------- | ---------------------------------------------------------------- |
| `npm start`                              | development server with auth, documents, SSE, and health proxies |
| `npm run build`                          | production build into `dist/frontend`                            |
| `npm test`                               | unit tests through the Angular CLI (Vitest)                      |
| `npx playwright test --reporter=line`    | end-to-end suite (starts the backend and the dev server)         |
| `npm run generate:env`                   | regenerate the two environment modules from `.env`               |
| `npx prettier --check src`               | formatting check                                                 |
| `npx tsc -p tsconfig.app.json --noEmit`  | app type check                                                   |
| `npx tsc -p tsconfig.spec.json --noEmit` | spec type check                                                  |

## What lives where

The application behaviour itself, the authentication flows, route guards, error mapping,
cross-tab session sync and the cookie posture the e2e suite asserts, is implemented in `src/app`
and exercised by the specs in `e2e/`; read those for details. The API contract, database and
migrations belong to the backend: `../backend/README.md`.

Generated by Angular CLI version 22.1.3.
