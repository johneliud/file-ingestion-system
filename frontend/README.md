# Frontend

Angular application of the Intelligent File Ingestion System. This document covers setup and
configuration only, getting a new developer from a fresh clone to a running system. For anything
backend-side (database, migrations, API/worker processes), see [`../backend/README.md`](../backend/README.md).

## Prerequisites

- **Node.js 24+** (see the root `README.md`) and **npm** (`package.json` pins
  `packageManager: npm@11.13.0`).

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

## Commands

| Command                                  | Purpose                                                          |
| ---------------------------------------- | ---------------------------------------------------------------- |
| `npm start`                              | development server with auth, documents, SSE, and health proxies |
| `npm run build`                          | production build into `dist/frontend`                            |
| `npm test`                               | unit tests through the Angular CLI (Vitest)                      |
| `npm run generate:env`                   | regenerate the two environment modules from `.env`               |
| `npx prettier --check src`               | formatting check                                                 |
| `npx tsc -p tsconfig.app.json --noEmit`  | app type check                                                   |
| `npx tsc -p tsconfig.spec.json --noEmit` | spec type check                                                  |

## What lives where

The application behaviour itself, the authentication flows, route guards, error mapping,
cross-tab session sync, and cookie posture are implemented in `src/app` and exercised by the
Vitest unit tests in `src/`; read those for details. The API contract, database and migrations
belong to the backend: `../backend/README.md`.

Generated by Angular CLI version 22.1.3.
