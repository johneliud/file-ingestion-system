# Frontend

Angular application of the Intelligent File Ingestion System. This document covers what is
specific to this application: environment configuration, the development proxy, the
authentication flows it implements, and how to verify them against the real backend.

## Development server

```bash
npm install
npm start        # ng serve, http://localhost:4200/
```

`npm start` first runs `npm run generate:env`, which reads `.env` and rewrites both
`src/environments/environment.ts` (production) and
`src/environments/environment.development.ts`. With no `.env` the documented defaults apply
(`apiBaseUrl: ''`, same-origin). Those generated modules are gitignored, so a first checkout does
not have them yet: run `npm run generate:env` once — or go through the npm scripts, which run it
before build, serve and test — before invoking raw `ng` commands.

The dev server proxies `/auth` and `/health` to the backend (`proxy.conf.js` →
`API_PROXY_TARGET`, default `http://localhost:8080`), so the browser only ever talks to
`http://localhost:4200` and the session cookie stays first-party. Production is same-origin as
well; `API_BASE_URL` therefore stays empty by default, and that key is the single place to change
it if the API is ever served from another origin.

## Environment configuration

`.env` is the single source of the public build-time configuration.
`scripts/generate-env.mjs` parses it and writes both `src/environments/environment.ts` and
`src/environments/environment.development.ts`, which is why tests and builds see the same values.

The parser accepts bare `KEY=VALUE` values only. Full-line `#` comments and blank lines are fine;
an inline `#` after a value and surrounding quotes are kept literally — quoting
`API_PROXY_TARGET="http://localhost:8080"` would make the proxy target fail. Copy the value shape
from `.env.example` and leave it unquoted.

| Key                | Default                 | Meaning                                             |
| ------------------ | ----------------------- | --------------------------------------------------- |
| `API_BASE_URL`     | `''`                    | Origin of the API; empty keeps requests same-origin |
| `API_PROXY_TARGET` | `http://localhost:8080` | Where the dev server proxies `/auth` and `/health`  |

| File                                          | Used by                                               | `production` | `apiBaseUrl` |
| --------------------------------------------- | ----------------------------------------------------- | ------------ | ------------ |
| `src/environments/environment.ts`             | production build (`ng build`), unit tests (`ng test`) | `true`       | from `.env`  |
| `src/environments/environment.development.ts` | development build (`ng serve`)                        | `false`      | from `.env`  |

`.env` is gitignored, and the generated file is rewritten by every `npm run generate:env`,
`npm start`, `npm run build`, and `npm test`; `.env.example` lists the supported keys. All of
these values are bundled into the browser or read by build tooling, so they are public: `.env`
holds no secrets, and a change to it needs a regeneration (and, for the proxy, a dev-server
restart).

## Authentication flows

The backend is the only authority. Every protected page state shown in the browser is a
representation of what the server last answered, re-read from `GET /auth/users/me`:

| Flow                                 | Request                                                    | Afterwards                                                                              |
| ------------------------------------ | ---------------------------------------------------------- | --------------------------------------------------------------------------------------- |
| Register                             | `POST /auth/users`                                         | The backend does not sign the user in, so the app routes to `/login?registered=<email>` |
| Sign in                              | `POST /auth/sessions`, then `GET /auth/users/me`           | The identity the server confirms is what the dashboard shows, other tabs notified       |
| Sign out                             | `DELETE /auth/sessions/current`, then `GET /auth/users/me` | State cleared from the server's answer, other tabs notified                             |
| Enter `/dashboard`                   | `GET /auth/users/me` (in `authGuard`)                      | Signed-in visitors pass, everyone else is redirected to `/login?returnUrl=<url>`        |
| Tab regains focus, other tab changes | `GET /auth/users/me`                                       | Same state as the server reports                                                        |

All requests carry the header `API-Version: 1`; the version is never in the URL, and the health
endpoints (which the backend exempts) are never called by this application.

### Route guards

`authGuard` and `guestGuard` decide which screen a visitor sees. They are user experience only:
the enforcement point is the backend's `requireAuth` middleware, which validates the session
cookie on every protected request. A guard that passes a visitor is a rendering decision, never
an authorisation.

### Cross-tab behaviour

When a visitor signs in or out, this tab publishes one message on a `BroadcastChannel`. The
message is `{ type: 'auth-state-changed' }` and carries no credentials — not the session cookie,
not a token, not the identity. Every tab that receives it re-reads `GET /auth/users/me` and
renders whatever the server answers, so a sign-out or sign-in in one tab appears in the others.

### CSRF status

**This application exchanges no CSRF token.** The backend has no issuance endpoint yet and does
not enforce a token on the state-changing routes, so the token flow is deferred to a backend
follow-up issue (the `IssueCSRFToken` / `ValidateCSRFToken` storage from issue #16 is not
exposed over HTTP). Until that issue lands, the interim CSRF defence is the approved cookie
configuration: `__Host-` prefix, `Secure`, `HttpOnly`, and `SameSite` behaviour. No token is
read from, or written to, the browser by this application. The end-to-end suite asserts exactly
this: the approved cookie attributes, and that no token material exists in any cookie, storage or
URL (`e2e/security.spec.ts`).

### Error handling

| Status                  | Shown to the visitor                                                                                                                       |
| ----------------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| 401 on sign-in          | "Incorrect email or password." (the backend answers identically for unknown email and wrong password, and the UI must not tell them apart) |
| 401 on a protected read | "Your session has expired. Please sign in again." and the session state is cleared                                                         |
| 409                     | The backend message verbatim, e.g. "email already exists"                                                                                  |
| 422                     | The backend message verbatim, e.g. "invalid registration input: password must be at least 15 characters"                                   |
| 400 / 406               | The status and the backend message; this indicates contract drift                                                                          |
| 500                     | A generic message; backend detail is not shown                                                                                             |
| no response             | A message about the server being unreachable                                                                                               |

## Why the Limen TypeScript SDK is not used

Issue #27 required the SDK (`limen-auth@0.2.2`) to be tried before the typed `HttpClient`
service was written. The verification spike (run against the installed package's public
exports) found no documented public API that points the SDK session store at our resource
endpoints:

- `createAuthClient` builds its session store with a hard-coded `GET <basePath>/me`. The
  documented `overrides` only remount a _plugin's_ base path and do not affect that loader —
  verified empirically: `overrides: { core: { basePath: '/users' } }` still requests
  `/auth/me`.
- `createAuthStore({ ctx, path })` can load another path, but a `RouteContext` is only
  obtainable from inside an SDK plugin definition, so a framework-less consumer would have to
  invent a hydration mechanism to reach it — which the issue's safeguards forbid.
- Even ignoring those two, the SDK's own store would keep requesting a route this backend does
  not serve (`/auth/me`) on mount, on focus and on cross-tab messages, and stay in a 404 error
  state; the only way to stop it (`initialSession`) also freezes `createAuthStore` into its
  signed-out branch.

The approved fallback was therefore used: a typed `HttpClient` service (`src/app/auth`) with
Angular signals. The SDK dependency is not part of `package.json`.

## Backend integration runbook

CI has neither the backend nor PostgreSQL, and the run below is the local equivalent. The flows
are deterministic and repeatable; the automated end-to-end suite (see the next section) executes
the browser parts against a real backend, and the steps below remain the manual reference.

What has actually been executed against this code:

- `npm run generate:env`, with and without `.env` present.
- `npx playwright test --reporter=line` against PostgreSQL (`files_ingestion_test`) and a
  Chromium installed with `npx playwright install chromium`: all eight authentication flows, the
  security checks, and the accessibility checks.
- `npm test -- --watch=false` — unit tests (service, guards, state sync, components).
- `npm run build` — production build; the bundle contains no absolute API origin.
- `npx tsc -p tsconfig.app.json --noEmit` and `npx tsc -p tsconfig.spec.json --noEmit` — type
  checks.
- `npx prettier --check` on the changed files.
- HTTP curl probes through the dev-server proxy against a local stub backend (not the real
  backend): `/health/live`, `/health/ready`, and an unauthenticated `/auth/users/me`.

The browser steps in this section are also covered by the automated suite; they stay here as the
manual reference.

### 1. Start the backend

From `backend/`:

```bash
cp .env.example .env   # then set APP_ENV, DATABASE_URL and AUTH_SECRET in .env
go tool goose -dir migrations postgres "$DATABASE_URL" up
go build -o bin/api ./cmd/api
./bin/api
```

Expect the API to log `HTTP server listening address=0.0.0.0:8080` and both health endpoints to
answer:

```bash
curl -i http://localhost:8080/health/live
curl -i http://localhost:8080/health/ready
```

### 2. Start the frontend through the proxy

From `frontend/`:

```bash
npm start
```

The proxy only serves the application; the API must be running for `/auth` to answer.

### 3. Exercise the flows

With the browser devtools network tab open on `http://localhost:4200/`, and following the
links in the header:

1. **Register** — `http://localhost:4200/register`. Submit `new.user@example.com` with a
   password of at least 15 characters.
   - Expect `POST /auth/users` with `API-Version: 1` → `201 {"id":"...","email":"..."}`.
   - Expect a redirect to `/login` with the success notice.
   - Submit the same email again → `409` and "email already exists" in the form.
   - Submit a 5-character password → the form explains the policy and sends nothing.
2. **Sign in** — `http://localhost:4200/login`. Use the account created above.
   - Expect `POST /auth/sessions` → `201`, a `Set-Cookie: __Host-session=...` response, and
     then `GET /auth/users/me` → `200` with the identity.
   - The dashboard shows the id and email from that response.
   - Sign in with a wrong password → `401` and "Incorrect email or password."; the typed
     values stay in the form.
3. **Protected route while signed out** — open `http://localhost:4200/dashboard` in a private
   window (no cookie). Expect a redirect to `/login?returnUrl=/dashboard`; signing in returns
   to `/dashboard`.
4. **Sign out** — on the dashboard, choose _Sign out_.
   - Expect `DELETE /auth/sessions/current` → `204`, then `GET /auth/users/me` → `401`.
   - Expect a redirect to `/login` and the header to offer _Sign in_ again.
5. **Refresh while signed in** — reload `/dashboard`. Expect `GET /auth/users/me` → `200` and
   the identity still displayed (server-managed session; nothing is stored in the browser).
6. **Two tabs** — sign out in one tab. The other tab re-reads `/auth/users/me`, answers `401`
   and shows the signed-out state without a reload. Confirm in the devtools network tab that
   the only cross-tab traffic is the `BroadcastChannel` message
   `{ type: 'auth-state-changed' }`.

### 4. Checks that do not need the backend

```bash
npm test -- --watch=false    # unit tests (service, guards, state sync, components)
npm run build                 # production build
```

These npm scripts run `npm run generate:env` first (`pretest`, `prebuild`), so they work on a
fresh checkout; a raw `npx ng test` / `npx ng build` fails with `TS2307` until the environment
module has been generated once.

## End-to-end tests (Playwright)

`playwright.config.ts` runs the real stack: it starts the backend (`go run ./cmd/api` from
`../backend`, pointed at the test database) and the dev server (`npm start -- --port 4300`), so
the browser talks to the same proxy configuration a developer uses. No authentication behaviour
is mocked in any spec; the only network interference is the deliberate abort of
`/auth/users/me` in the unreachable-server case.

One-time setup:

```bash
npx playwright install chromium
cd ../backend && go tool goose -dir migrations postgres "$TEST_DATABASE_URL" up
```

Run it from `frontend/`:

```bash
TEST_DATABASE_URL=postgres://USER:PASSWORD@localhost:5432/files_ingestion_test?sslmode=disable \
  npx playwright test --reporter=line
```

Credentials and addresses come from the environment only; nothing is committed.

| Variable            | Default                                    | Meaning                                                   |
| ------------------- | ------------------------------------------ | --------------------------------------------------------- |
| `TEST_DATABASE_URL` | — (required; falls back to `DATABASE_URL`) | Test database the backend runs against and the specs seed |
| `AUTH_SECRET`       | `e2e-playwright-auth-secret-00001`         | 32-byte test fixture, not a real secret                   |
| `E2E_API_PORT`      | `8080`                                     | Port the spawned backend listens on                       |
| `E2E_WEB_PORT`      | `4300`                                     | Port the spawned dev server listens on                    |

Test data: every spec registers a fresh account whose address carries a `crypto.randomUUID()`
suffix, so the suite is re-runnable against the same database; the rows accumulate and need no
cleanup. The expiry spec moves that account's `sessions.expires_at` into the past with `psql` to
exercise the backend's own enforcement.

The specs are grouped as `e2e/auth.spec.ts` (registration and sign-in, invalid credentials,
duplicate registration, protected routes and the return URL, reload persistence, logout
invalidation, cross-tab synchronisation, server-side session expiry, unreachable server),
`e2e/security.spec.ts` (session cookie attributes, absence of client-side token storage, the
`API-Version: 1` header and the absence of health calls, revalidation after reload and after
cross-tab events) and `e2e/a11y.spec.ts` (WCAG 2.2 AA on the three screens: keyboard operation,
focus indicators and focus management, error association, contrast in both color schemes,
responsive viewports, and aria snapshots).

## Commands

| Command                               | Purpose                                                               |
| ------------------------------------- | --------------------------------------------------------------------- |
| `npm start`                           | development server on `http://localhost:4200/` with the `/auth` proxy |
| `npm run build`                       | production build into `dist/frontend`                                 |
| `npm test`                            | unit tests through the Angular CLI (Vitest)                           |
| `npx prettier --check src`            | formatting check                                                      |
| `npm run generate:env`                | regenerate the two environment modules from `.env`                    |
| `npx playwright test --reporter=line` | end-to-end suite (starts the backend and the dev server)              |

`npm start`, `npm run build`, and `npm test` regenerate the environment module first
(`prestart`, `prebuild`, `pretest`), so `.env` is always the source the build resolves.

## Generated by

Angular CLI version 22.1.3.
