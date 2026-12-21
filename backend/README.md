# Backend

Go backend of the Intelligent File Ingestion System. It runs as two independent
processes: the **API** (`cmd/api`) and the **worker** (`cmd/worker`).

## Prerequisites

- Go (see the `go` directive in `go.mod`)
- `goose`, already pinned as a tool dependency in `go.mod`, so `go tool goose`
  works without a separate install
- A reachable PostgreSQL server
- Docker with the Compose plugin, for local MinIO (see
  [Object storage](#object-storage))

## Configuration

Both processes read their configuration from environment variables. A `.env`
file in this directory is loaded automatically when present, but variables that
are already set in the environment take precedence. Every command below is run
from this directory.

Create your local file from the template:

```bash
cp .env.example .env
```

| Variable                    | Used by        | Default                 | Notes                                                                   |
| --------------------------- | -------------- | ----------------------- | ----------------------------------------------------------------------- |
| `APP_ENV`                   | API and worker | -                        | Required. Free-form (`local`, `test`, `production`); `production` makes the log format default to JSON. |
| `DATABASE_URL`              | API and worker | -                        | Required. PostgreSQL URL: `postgres://USER:PASSWORD@HOST:5432/DATABASE`. |
| `AUTH_SECRET`               | API            | -                        | Required. Exactly 32 bytes; generate with `openssl rand -hex 16`.       |
| `AUTH_BASE_URL`             | API            | `http://localhost:8080` | Absolute `http`/`https` URL with a host. Must be the browser-facing origin of the application, the origin browsers send, which may differ from the API listen address (the Angular dev proxy on port 4200 needs `http://localhost:4200`); it defaults to `http://localhost:8080`, which equals the API listen address only when the API listens on localhost port 8080. |
| `STORAGE_ENDPOINT`          | API, worker    | -                        | Required for the API and worker processes. Host and port without a scheme, for example `127.0.0.1:9000`. |
| `STORAGE_ACCESS_KEY`        | API, worker    | -                        | Required for the API and worker processes. Access key id; no default. |
| `STORAGE_SECRET_KEY`        | API, worker    | -                        | Required for the API and worker processes. Secret access key; no default. |
| `STORAGE_BUCKET`            | API, worker    | -                        | Required for the API and worker processes. Private bucket for uploads. |
| `STORAGE_USE_SSL`           | API, worker    | `false`                 | `true` or `false`; use `true` for HTTPS endpoints.                      |
| `STORAGE_MAX_UPLOAD_BYTES`  | API, worker    | `26214400`              | Positive number of bytes (25 MiB); larger uploads are rejected.         |
| `STORAGE_UPLOAD_STALE_AFTER`| API, worker    | `10m`                   | Positive Go duration after which an unfinished upload is recovered.     |
| `API_HOST`                  | API            | `0.0.0.0`               | Must not be empty.                                                      |
| `API_PORT`                  | API            | `8080`                  | Integer between 1024 and 65535.                                         |
| `API_READ_HEADER_TIMEOUT`   | API            | `5s`                    | Positive Go duration.                                                   |
| `API_IDLE_TIMEOUT`          | API            | `2m`                    | Positive Go duration.                                                   |
| `API_SHUTDOWN_TIMEOUT`      | API            | `30s`                   | Positive Go duration.                                                   |
| `WORKER_CONCURRENCY`        | Worker         | `2`                     | Integer greater than zero.                                              |
| `OPENROUTER_API_KEY`        | Worker         | -                       | Required. OpenRouter API key; a secret that never reaches logs.         |
| `OPENROUTER_MODEL`          | Worker         | -                       | Required. Model name the summarization provider is called with.          |
| `OPENROUTER_BASE_URL`       | Worker         | `https://openrouter.ai/api/v1` | Absolute `http`/`https` URL with a host.                     |
| `OPENROUTER_TIMEOUT`        | Worker         | `2m`                    | Positive Go duration; the deadline of one provider call.               |
| `OPENROUTER_MAX_INPUT_TOKENS` | Worker       | `100000`                | Integer greater than zero; input budget of one provider call.          |
| `OPENROUTER_MAX_OUTPUT_TOKENS` | Worker      | `2048`                  | Integer greater than zero; output budget of the final answer.          |
| `EXTRACTION_TIMEOUT`        | Worker         | `90s`                   | Positive Go duration; the deadline of one extraction.                   |
| `EXTRACTION_MAX_PDF_BYTES`  | Worker         | `26214400`              | Positive number of bytes (25 MiB); largest PDF the extractor reads.     |
| `EXTRACTION_MAX_PAGES`      | Worker         | `1000`                  | Integer greater than zero; most pages the extractor reads.              |
| `JOB_MAX_ATTEMPTS`          | API and worker | `3`                     | Integer greater than zero; attempts one job may consume, written onto every job the API enqueues. |
| `JOB_LEASE_DURATION`        | API and worker | `2m`                    | Positive Go duration; how long a claimed job stays leased.              |
| `JOB_LEASE_RENEWAL_INTERVAL`| API and worker | `30s`                   | Positive Go duration shorter than `JOB_LEASE_DURATION`; how often a worker renews the lease of the job it is running.|
| `JOB_FIRST_RETRY_DELAY`     | API and worker | `30s`                   | Positive Go duration; wait after the first failed attempt.              |
| `JOB_SECOND_RETRY_DELAY`    | API and worker | `2m`                    | Positive Go duration; wait after every later failed attempt.            |
| `JOB_RECOVERY_INTERVAL`     | API and worker | `30s`                   | Positive Go duration; cadence of the worker recovery scans for expired job leases and stale uploads. |
| `JOB_RECOVERY_BATCH_SIZE`   | API and worker | `50`                    | Integer greater than zero; batch limit of each recovery scan.           |
| `CLEANUP_CONCURRENCY`       | Worker         | `1`                     | Integer greater than zero; cleanup jobs a worker process may run at once. |
| `CLEANUP_LEASE_DURATION`    | Worker         | `2m`                    | Positive Go duration; how long a claimed cleanup job stays leased.      |
| `CLEANUP_LEASE_RENEWAL_INTERVAL` | Worker    | `30s`                   | Positive Go duration shorter than `CLEANUP_LEASE_DURATION`; how often a worker renews the lease of the cleanup job it is running. |
| `CLEANUP_BACKOFF_BASE`      | Worker         | `30s`                   | Positive Go duration; first retry delay of a failed cleanup attempt.    |
| `CLEANUP_BACKOFF_MAX`       | Worker         | `1h`                    | Positive Go duration not shorter than `CLEANUP_BACKOFF_BASE`; maximum retry delay of a failed cleanup attempt. |
| `CLEANUP_RECOVERY_INTERVAL` | Worker         | `30s`                   | Positive Go duration; cadence of the worker recovery scan for expired cleanup job leases. |
| `CLEANUP_RECOVERY_BATCH_SIZE` | Worker       | `50`                    | Integer greater than zero; batch limit of the cleanup lease recovery scan. |
| `LOG_LEVEL`                 | API and worker | `INFO`                  | One of `DEBUG`, `INFO`, `WARN`, `ERROR`.                                |
| `LOG_FORMAT`                | API and worker | `text`                  | One of `text` or `json`.                                                |

Never commit real values: `.env` is git-ignored; use placeholders such as
`postgres://USER:PASSWORD@HOST:5432/DATABASE` in any command you share.

## Object storage

Uploads are stored in an S3-compatible object store. Locally this is MinIO,
started from the repository root with:

```bash
docker compose up -d
```

Stop it with `docker compose down`, or `docker compose down -v` to also remove the
stored data.

That command starts a single MinIO service (S3 API on `127.0.0.1:9000`, web
console on `http://localhost:9001`), creates the private bucket `documents`, and
uses the root credentials `minioadmin` / `minioadmin` by default. The credentials
and bucket name can be overridden in a root `.env` file
(`STORAGE_ACCESS_KEY`, `STORAGE_SECRET_KEY`, `STORAGE_BUCKET`); mirror any change
in `backend/.env` so both processes reach the same instance.

The container images are elestio builds of MinIO OSS, because MinIO no longer
publishes container images for the community edition. The bundled `mc` client
creates the private bucket, so no separate tooling is needed; review the images
before upgrading them.

The matching backend configuration, already present in `.env.example`, is:

```bash
STORAGE_ENDPOINT=127.0.0.1:9000
STORAGE_ACCESS_KEY=minioadmin
STORAGE_SECRET_KEY=minioadmin
STORAGE_BUCKET=documents
STORAGE_USE_SSL=false
```

Both processes require all four `STORAGE_*` values above and fail startup with a
clear "is required" error when any is missing, so a half-configured deployment is
never accepted silently. The worker process requires them because extraction
reads the stored object and cannot run without it. The worker process also
requires `OPENROUTER_API_KEY` and `OPENROUTER_MODEL`, because summarization
completes the documents it extracts and cannot run without a provider.

### Storage adapter

Objects are read and written through the `ObjectStorage` interface in
`internal/platform/storage`, which carries no vendor types so the production S3
adapter can replace the local one without touching callers. The MinIO
implementation is `storage.NewMinioStore(config.StorageConfig)`.

`Put` streams directly to the store and never buffers a whole object: the SDK
uploads bounded parts, so an upload of any size holds at most one part buffer
(16 MiB by default, derived from `STORAGE_MAX_UPLOAD_BYTES`) plus its signing
buffers. A caller that does not know the length of a stream passes
`storage.UnknownSize`; a stream longer than `STORAGE_MAX_UPLOAD_BYTES` aborts the
upload and leaves no object behind. `Delete` is idempotent, so removing an
object that is already absent succeeds.

The adapter never logs credentials, object content, or object keys.

## Upload validation

Upload content is validated against its bytes, never the filename or the
`Content-Type` the client sends. The `internal/validation` package owns that:

- The extension allowlist is `.pdf`; every other extension is rejected before
  the upload reaches the store.
- `Check` peeks a bounded number of leading bytes (64 KiB) and runs the checks
  a bounded peek can settle: the extension allowlist, the content-derived
  media type, and the PDF signature. The media type must be `application/pdf`.
  The reader `Check` returns continues the stream after the peek, so the upload
  can be stored without re-reading anything.
- `VerifyStored` reads the stored object back through the `ObjectStorage`
  interface in bounded chunks and re-validates the PDF structure: the header,
  the `startxref` trailer and the trailing `%%EOF` marker. No pass buffers a
  whole object: the largest single read is 32 KiB.
- The SHA-256 of an upload is computed while it streams, with `NewHashReader`,
  and compared against the digest of the stored object, so the object that was
  accepted is proven to be the one that was stored.
- `SanitizeFilename` reduces a client-supplied filename to display metadata
  only: it strips path components, rejects control characters and invalid
  UTF-8, and enforces the 255 character limit of `documents.original_filename`
  on rune boundaries.

Rejecting an upload that fails either check, and enforcing the upload size
limit while the stream is read, belong to the upload endpoint documented in
[Documents](#documents).

## Document repository

`internal/platform/documents` owns the `documents` table. It reads and writes
it with pgx over `pgxpool`, and every statement binds its values as
parameters, so no query is built from user input:

- `Reserve` inserts a row in the `uploading` state with a server-generated
  document id and the opaque key `users/{user_id}/{document_id}`, before any
  bytes are written, so an interrupted upload stays discoverable.
- `MarkUploaded` and `MarkFailed` are guarded by
  `WHERE id = $1 AND user_id = $2 AND upload_status = 'uploading'` and report
  whether the transition applied, so a retry cannot double-apply it. Both
  states are terminal.
- `RequestDeletion` runs in one transaction: it locks the caller's own document
  row, refuses `uploading` with `ErrUploadInProgress`, leaves an already
  `deleting` document untouched, and otherwise moves an active `uploaded` or
  `failed` document to `deletion_status = 'deleting'` while recording one
  `document_cleanup_jobs` row with the stored storage key. The guarded update
  and cleanup insert commit together, so a failed insert leaves the document
  active and repeated requests cannot create duplicate cleanup jobs; it reports
  whether the transition applied.
- `GetByID` reads a single document scoped to its owner and reports
  `documents.ErrNotFound` for another user's document, so ownership is not
  disclosed.
- `ListByUser` reads the caller's documents with `deletion_status = 'active'`,
  ordered newest first, and is what the document library endpoint serves.
- `RecoverStaleUploads` is the bounded recovery pass for uploads that stayed
  in `uploading` past `STORAGE_UPLOAD_STALE_AFTER`. It claims a batch of stale
  rows with `FOR UPDATE SKIP LOCKED`, confirms each one against the
  `ObjectStorage` interface, deletes any object that is still there, and marks
  the row `failed` through the same guarded transition. Concurrent passes
  therefore cannot abandon the same upload twice.
- `MarkExtracting` moves a document into `extracting` under the same guarded
  form the upload transitions use plus a matching running job lease, so a retry
  cannot double-apply it and a worker whose lease moved on changes nothing.
- `CompleteExtraction` moves a document from `extracting` into `summarizing`
  inside one transaction guarded by ownership, `upload_status = 'uploaded'`,
  processing eligibility, `deletion_status = 'active'` and a matching running
  job lease token. The companion content write only runs when the transition
  applies, so a stale worker or a document under deletion writes neither content
  nor status, and a write that fails rolls the transition back.
- `CompleteProcessing` marks a document `completed` and stamps `completed_at`
  inside the caller's transaction, guarded by the upload and deletion status so
  a document another user owns, or one that left the processing lifecycle, keeps
  its status columns untouched.
- `EnforceRetention` runs in that same transaction: it moves the user's
  completed documents past `MaxRetainedDocuments`, the five-document limit the
  specification sets per account, into the deletion lifecycle and records one
  cleanup job for each, answering how many documents it moved. Documents already
  under deletion are excluded from the selection.
- `MaxRetainedDocuments` is that five-document retention limit, the value the
  completion writer enforces it with.

`CompleteUpload` settles the upload inside one transaction: it applies the
guarded transition and then runs the companion write the caller passes, which
only runs when the transition applied. The upload flow passes the enqueue of a
processing job, so the job and the `uploaded` status commit together or not at
all. A companion write that fails rolls the transition back and leaves the row
`uploading` for the recovery pass.

## Processing job repository

`internal/platform/jobs` owns the `processing_jobs` rows, and reads and writes
them with pgx over `pgxpool`, with every statement binding its values as
parameters. It follows the job execution rules of the database design
specification:

- `Claim` opens a short transaction, selects the earliest queued job whose
  document is `uploaded` and `active` with `FOR UPDATE OF j SKIP LOCKED`, moves
  it to `running`, increments `attempts` and gives it a fresh lease token and
  expiration. An empty queue reports `jobs.ErrNoEligibleJob`, and a locked row is
  skipped rather than waited on, so two workers claiming the same queue take
  different jobs.
- `Complete`, `Fail` and `FailPermanently` are guarded by `status = 'running'`
  and the lease token the caller holds, plus the document still being `active`,
  and report whether the guarded write applied. A worker without the current
  lease writes nothing, and a document under deletion keeps its status columns
  untouched.
- `Renew` extends `lease_expires_at` of a running job by `JOB_LEASE_DURATION`
  under the same lease guard, and reports whether the guarded write applied. The
  processing pipeline calls it while a job runs, and a renewal that no longer
  applies tells the pipeline to stop without committing anything.
- `Fail` records the cause and either requeues the job with
  `available_at = now() +` the retry delay of the attempt that failed (30
  seconds, then 2 minutes), or, once the attempts are exhausted, marks the job
  `failed`, clears the lease and sets the document's `processing_status` to
  `failed`. The lease is always cleared.
- `FailPermanently` records a failure retrying cannot resolve and immediately
  marks the job and its active document `failed`, clears the lease and leaves
  the consumed attempt count unchanged, so no further attempt is scheduled.
- `RecoverExpired` claims up to `JOB_RECOVERY_BATCH_SIZE` expired running jobs
  whose document is `active` with `FOR UPDATE OF j SKIP LOCKED`, ordered by
  lease expiration. A job with attempts remaining is requeued with the retry
  delay of the consumed attempt and its document keeps its non-terminal
  processing stage; an exhausted job is marked `failed` with its active
  document's `processing_status` set to `failed`. Every recovered job has its
  lease token and expiration cleared, and a document under deletion and a job
  held by another worker are skipped.
- `Enqueue` records the job of a document with `ON CONFLICT (document_id) DO
  NOTHING`, so a retried completion cannot enqueue twice; it runs inside the
  transaction of the guarded upload transition, through the `CompleteUpload`
  seam of the documents repository.
- The timings come from the configuration (`JOB_MAX_ATTEMPTS`,
  `JOB_LEASE_DURATION`, `JOB_FIRST_RETRY_DELAY`, `JOB_SECOND_RETRY_DELAY`), and
  a repository built with unusable timings is refused at construction, so a
  misconfigured process fails at startup rather than while a job runs.

The upload flow enqueues one processing job for every accepted upload.

## Cleanup job repository

`internal/platform/cleanup` owns the `document_cleanup_jobs` rows and the
ordered document deletion transaction, and reads and writes them with pgx over
`pgxpool`, with every statement binding its values as parameters:

- `Claim` opens a short transaction, selects up to the caller's limit of queued
  cleanup jobs whose document is still `deleting` with `FOR UPDATE SKIP LOCKED`,
  moves each to `running`, increments `attempts` and gives it a fresh lease
  token and expiration. An empty queue reports `cleanup.ErrNoEligibleJob`, so a
  cleanup job for a non-deleting document is never claimed, and concurrent
  workers never claim the same job.
- `Renew` extends `lease_expires_at` by `CLEANUP_LEASE_DURATION` under the same
  running status, lease token and deleting document guards, and reports whether
  the guarded write applied.
- `Requeue` releases the lease under its current token, records the cause and
  makes the job available again after the exponential backoff and jitter of the
  attempt that failed: the delay starts at `CLEANUP_BACKOFF_BASE`, doubles per
  attempt up to `CLEANUP_BACKOFF_MAX`, and is reduced by a bounded random
  jitter. Retries are indefinite and a stale lease holder changes nothing.
- `RecoverExpired` claims up to the recovery batch size of expired running
  cleanup jobs with `FOR UPDATE SKIP LOCKED`, clears their lease and requeues
  them with the same backoff, so an abandoned job stays durable.
- `Complete` locks the cleanup job, verifies its lease token and confirms the
  document is still `deleting`, then deletes `section_summaries`,
  `summarization_runs`, `document_summaries`, `document_content_chunks`,
  `document_contents`, `processing_jobs`, `document_cleanup_jobs` and `documents`
  in the approved foreign-key safe order inside one transaction. A stale lease,
  a wrong document or a non-deleting document removes nothing, and a failure
  rolls the whole deletion back.

## Extraction content repository

`internal/platform/contents` owns the `document_contents` rows and their
`document_content_chunks` rows. It reads and writes them with pgx over
`pgxpool`, and every statement binds its values as parameters:

- `Save` wraps `SaveInTx` in a transaction, and `SaveInTx` performs the
  replacement inside the caller's transaction: it confirms ownership against
  `documents.user_id`, deletes the previous chunks and the previous result row,
  inserts the new result and its chunks numbered from one, so a retry never
  leaves duplicate or partial chunks and a failure mid-way leaves the previous
  result intact.
- `SaveInTx` lets the worker commit extraction content in the same transaction
  as the document's transition to `summarizing`, so stale or deleting documents
  never persist content or change status.
- Every read joins through `documents.user_id`, so another user's document
  reports `contents.ErrNotFound` or `contents.ErrDocumentNotFound` instead of
  disclosing that it exists.
- `Read` returns one result with its chunks ordered by `chunk_index` from a
  single statement, so the result and its chunks are read as one snapshot.
- The caller never supplies counts: the repository numbers the chunks and
  computes `page_count`, `chunk_count` and `character_count`, and rejects an
  extractor or a page number the columns cannot hold before the transaction
  opens.

Summaries are stored in `document_summaries` and are not stored here.

## Processing pipeline

`internal/app/worker` is the worker process. It claims processing jobs and runs
the processing pipeline over them until the process is asked to stop:

- `Run` starts `WORKER_CONCURRENCY` goroutines, each claiming and running jobs
  in a loop, `CLEANUP_CONCURRENCY` cleanup goroutines, each claiming and
  running cleanup jobs in a loop, and separate recovery goroutines. An empty
  queue makes a claiming goroutine pause for a bounded interval rather than
  spin on the database, because `LISTEN/NOTIFY` is not wired yet and the jobs
  table stays the source of truth. A cancellation stops the claims and the
  recovery loops, and the pass then waits for the processing and cleanup jobs in
  flight and the recovery passes to settle before closing the pool.
- The recovery goroutines run immediately and then every
  `JOB_RECOVERY_INTERVAL`, without blocking the claiming loops. One calls
  `jobs.Repository.RecoverExpired` with `JOB_RECOVERY_BATCH_SIZE`; the other
  calls `documents.Repository.RecoverStaleUploads` with
  `STORAGE_UPLOAD_STALE_AFTER` and the same batch size, confirming stored
  objects through the storage adapter and removing objects still present.
  Recovery logs carry counts and job or document identifiers only, never
  document content, storage keys or credentials.
- The cleanup recovery goroutine runs immediately and then every
  `CLEANUP_RECOVERY_INTERVAL`, calling `cleanup.Repository.RecoverExpired` with
  `CLEANUP_RECOVERY_BATCH_SIZE`.
- `RunCleanupOnce` claims at most one eligible cleanup job and runs it: it
  deletes the stored object through the `ObjectStorage` interface outside the
  database transaction, treating an already-absent object as successfully
  deleted, and then commits the ordered deletion transaction. On an object or
  database failure it releases the lease and requeues the job with the
  configured backoff without changing the document's upload or processing
  statuses. The lease is renewed every `CLEANUP_LEASE_RENEWAL_INTERVAL` while
  the job runs. Cleanup log lines carry the cleanup job id, document id,
  attempt, outcome and duration only, never the storage key or document
  content.
- `RunOnce` is the same one claim and one pipeline: it reports
  `jobs.ErrNoEligibleJob` when the queue holds nothing, which is the seam the
  integration tests drive one pass with.

One claimed job runs the same pipeline:

1. The stored object is read through the `ObjectStorage` interface into memory,
   bounded by `EXTRACTION_MAX_PDF_BYTES`: an object past the cap fails with
   `extraction.ErrSizeExceeded` before the extraction library reads any of it.
2. The document moves to `processing_status = 'extracting'` under the current
   job's lease token, the transition the database design specification requires
   before text is extracted.
3. The extraction engine dispatches the PDF to its extractor under a deadline of
   `EXTRACTION_TIMEOUT` and a limit of `EXTRACTION_MAX_PAGES`.
4. The result is stored for the owning user through
   `contents.Repository.SaveInTx` and the document moves to
   `processing_status = 'summarizing'` in one transaction through
   `documents.Repository.CompleteExtraction`, which verifies ownership, upload
   status, processing eligibility, active deletion status and the current running
   job lease before replacing the chunks and result. A stale worker or a deleting
   document writes no content and changes no status, and a failed write rolls
   both the result and the transition back.
5. The ordered chunks are read back and summarized outside any transaction: the
   engine loads the run of the job, or records one, computes the content
   fingerprint from the ordered chunks, and calls the provider section by
   section, storing each section before the next one begins so a stopped attempt
   leaves its finished sections behind.
6. The validated result is committed in one transaction: the document is locked
   and confirmed `active`, the lease token is verified, the summary row is
   upserted, the document is marked `completed` with `completed_at`, the job and
   the run are marked completed, and the five-document retention limit is
   enforced with one cleanup job per document that exceeds it.

The lease is renewed every `JOB_LEASE_RENEWAL_INTERVAL` while the job runs. A
renewal that no longer applies means the lease moved on, so the pipeline stops
and commits nothing.

A retryable failed attempt is recorded through `jobs.Repository.Fail`, which
requeues the job with the configured retry delay while attempts remain and, once
they are exhausted, marks the job and its document `failed`. A cancellation, a
lost lease, or a document that entered deletion leaves the job running and
unsettled instead, so no partial result and no completed job is written for it.

A retryable summarization failure leaves the run running and its sections
stored, so the next attempt resumes them instead of repeating their provider
calls. A permanent failure (the provider classified it as such, or the content
carries no text, exceeds the input budget, needs more sections than the
configured maximum, or the provider answered outside the structured summary
contract) settles the run failed, records the cause on it, and records the
failure through `jobs.Repository.FailPermanently`, which marks the job and its
active document `failed`, clears the lease and schedules no further attempt on
that same first failure. The consumed attempt count is left unchanged and the
extracted content and any existing successful summary stay untouched.
`completed` and `completed_at` keep their documented meaning and are set only
after both extraction and summarisation succeed.

Log lines carry the document id, the job id, the attempt, the outcome and the
duration of one attempt, and never the extracted text or any user content.

## Database

Create the database named in `DATABASE_URL` before starting either process;
both fail to start when the database is missing or unreachable:

```bash
createdb DATABASE_NAME
```

(`psql -c 'CREATE DATABASE DATABASE_NAME;'` works equally well.)

Apply the migrations, then check their state:

```bash
go tool goose -dir migrations postgres "$DATABASE_URL" up
go tool goose -dir migrations postgres "$DATABASE_URL" status
```

Roll back the most recent migration with:

```bash
go tool goose -dir migrations postgres "$DATABASE_URL" down
```

## Running

Start the API (it listens on `API_HOST:API_PORT`, `0.0.0.0:8080` by default):

```bash
go run ./cmd/api
```

Start the worker in a second terminal:

```bash
go run ./cmd/worker
```

### Health endpoints

| Endpoint         | Description                                                                        |
| ---------------- | ---------------------------------------------------------------------------------- |
| `GET /health/live`  | Reports the process is alive. Does not use the database.                        |
| `GET /health/ready` | Reports readiness by checking PostgreSQL connectivity. 503 when it is unavailable. |

Use them to verify a run:

```bash
curl http://localhost:8080/health/live
curl http://localhost:8080/health/ready
```

## Authentication and CSRF protection

Every application route lives under the versioned group, so it carries the
`API-Version` header and runs the version check first; the health endpoints stay
outside the group and are unversioned.

| Endpoint                        | Description                                                                                                   |
| ------------------------------- | ------------------------------------------------------------------------------------------------------------- |
| `POST /auth/users`              | Registers an account. Pre-session, so it is guarded by its `Origin` header.                                    |
| `POST /auth/sessions`           | Authenticates and creates a session; the session token travels only in the cookie. Pre-session, so `Origin` guards it. |
| `DELETE /auth/sessions/current` | Revokes the current session and always clears the session cookie.                                              |
| `GET /auth/users/me`            | Answers the authenticated user's own resource.                                                                 |
| `GET /auth/csrf`                | Issues a fresh synchronizer token for the current session and replaces the stored hash. Requires a valid session. |

CSRF protection follows the synchronizer-token design of
`docs/database-design-specification.md` (section 4.2):

- A cryptographically random token is generated per session and only its
  SHA-256 hash is stored; the raw token is returned once by `GET /auth/csrf`
  with `Cache-Control: no-store`.
- Every state-changing request under the versioned routes (`POST`, `DELETE`,
  `PUT`, `PATCH` and the rest) that carries a valid session must present that
  token in the `X-CSRF-Token` header, and it is compared against the stored
  hash in constant time. The guard deliberately skips the token check when the
  request carries no valid session, because such a request has nothing to forge
  with, so a session-less logout still answers `204`. Reissuing a token
  invalidates the previous one.
- `GET`, `HEAD` and `OPTIONS` are safe methods and never modify state, so they
  are unaffected by the guard.
- A rejected request answers one generic `403` `{"error":"request rejected"}`,
  so a caller cannot tell a token rejection from an Origin rejection apart.
  The guard never answers a session failure itself: a request with no valid
  session falls through to `requireAuth`, which answers its own generic `401`
  `{"error":"authentication required"}`.
- Registration and login have no session yet, so their `Origin` header is the
  pre-session safeguard: a present `Origin` must name the scheme and host of
  `AUTH_BASE_URL`, while an absent one is accepted because only browsers send it.

The session, cookie and authentication architecture is unchanged: the cookie is
still `__Host-session`, HttpOnly, `Secure` and `SameSite=Lax`.

## Documents

| Endpoint          | Description                                                                                                   |
| ----------------- | ------------------------------------------------------------------------------------------------------------- |
| `POST /documents` | Uploads one supported document, validates it, and stores it privately.                                         |
| `GET /documents`  | Lists the caller's documents with `deletion_status = 'active'`, ordered newest first.                         |
| `GET /documents/events` | Streams the caller's active document state changes as Server-Sent Events.                              |
| `GET /documents/{id}` | Reads the upload, processing and deletion state of the caller's own document, with its display metadata and its safe processing failure information. |
| `DELETE /documents/{id}` | Requests deletion of the caller's own `uploaded` or `failed` document, marking it `deleting` and recording its cleanup job. |
| `GET /documents/{id}/summary` | Reads the stored summary of the caller's own document.                                              |
| `GET /documents/{id}/summary/download` | Downloads the stored summary as a plain-text attachment.                                     |

All routes carry the `API-Version` header, so they live under the versioned
group and run its version check first. `POST /documents` and
`DELETE /documents/{id}` change state, so they require a valid session and the
`X-CSRF-Token` header; every `GET` route requires a valid session and, as a safe
method, is unaffected by the CSRF guard. A document that belongs to another user
is answered the same way as one that does not exist, so ownership is not
disclosed.

### List documents

`GET /documents` returns `{"documents": [...]}`
containing only the authenticated user's documents with `deletion_status = 'active'`,
ordered by `created_at` descending (newest first).

Each item contains the same metadata as `GET /documents/{id}`:
`id`, `original_filename`, `mime_type`, `file_extension`, `file_size_bytes`,
`sha256`, `upload_status`, `processing_status`, `processing_error`,
`deletion_status`, `completed_at`, `created_at`, `updated_at`. The `storage_key`
is never exposed.

An empty result returns `{"documents": []}`.

### Document events stream

`GET /documents/events` returns `Content-Type: text/event-stream` with
`Cache-Control: no-cache` for the authenticated caller. It requires a valid
session and the `API-Version` header like the other document routes, and an
unauthenticated request answers the same `401` behavior.

The stream reports persisted state changes for the caller's active documents
only, as `document` events:

```
event: document
data: {"id":"...","original_filename":"...","processing_status":"extracting",...}

```

The data payload is the same safe document view that `GET /documents` and
`GET /documents/{id}` return, including `processing_error`. It never carries a
storage key, raw error text, provider detail, or another user's document, and
it carries no synthetic progress percentages. Every event reflects the state
stored in PostgreSQL; the server never emits a state the database does not
hold.

The server sends periodic `: heartbeat` comments while the stream is open, so
an idle stream stays alive. It reconciles the caller's persisted active
documents about once per second without extra schema, triggers, or
`LISTEN/NOTIFY`, and writes a heartbeat comment every 15 seconds. Documents that
leave the active set, such as documents marked `deleting`, stop being streamed
without a deletion event.

The first connection response establishes the server's baseline and emits no
events for existing documents. There is no replay or durable notification
history, so clients reconcile with authoritative reads (`GET /documents` or
`GET /documents/{id}`) on connect and reconnect before applying the events that
arrive after the connection is open.

### Delete a document

`DELETE /documents/{id}` requests deletion of the caller's own document. The
request requires a valid session, the `API-Version` header, and the
`X-CSRF-Token` header.

The document is eligible when it belongs to the caller, its `deletion_status`
is `active`, and its `upload_status` is `uploaded` or `failed`. One transaction
moves it to `deletion_status = 'deleting'` and records one
`document_cleanup_jobs` row carrying the stored storage key. The document's
`upload_status`, `processing_status`, and `completed_at` are not modified, and a
transaction failure leaves the document active with no cleanup job.

| Status | Meaning |
| ------ | ------- |
| `202`  | The owned document is eligible and now `deleting`, or was already `deleting`. The body is empty. |
| `401`  | The request carries no valid session. |
| `403`  | The state-changing request carries no valid CSRF token or Origin. |
| `404`  | No document with that id belongs to the caller; malformed ids answer the same way. |
| `409`  | The owned document is still `uploading`; it stays active with no cleanup job, and the body carries `{"error":"document upload is still in progress"}`. |

Repeated requests for an already `deleting` owned document answer `202`
without creating duplicate cleanup jobs. A deleting document remains readable
through `GET /documents/{id}` for diagnostics, while it is excluded from
`GET /documents`, `GET /documents/events` active streams, processing job
claims, and retention selection. The worker cleanup process removes the stored
object and then the document rows in the approved order; this endpoint only
requests the deletion.

### Processing failure information

Both document reads answer one nullable `processing_error` field, and nothing
else about a failure:

```json
{
  "processing_error": {
    "category": "processing",
    "message": "The document could not be processed."
  }
}
```

The field is derived from the persisted status columns alone, so it is a bounded
set of stable, user-facing explanations:

| Category     | Persisted state                | Meaning                                                     |
| ------------ | ------------------------------ | ----------------------------------------------------------- |
| `upload`     | `upload_status = 'failed'`     | The upload never settled, so no object backs the document.   |
| `processing` | `processing_status = 'failed'` | The processing job failed permanently or exhausted its allowed attempts. |

A document that reached neither terminal state, so one that is `pending`,
`extracting`, `summarizing` or `completed`, answers `processing_error` as
`null`. The category and the message never repeat the internal cause: the
`processing_jobs.last_error` text, the error a summarization run recorded, any
provider response body, the storage key, a stack trace and a credential all
stay on the server, where only the log lines and operator tooling read them.

### Upload behaviour

The request is `multipart/form-data` carrying exactly one `file` part. A
request that is not multipart, that carries no part, that carries a part
another name, or that carries more than that one part is answered `400`.

The flow never buffers the whole file:

1. The leading bytes of the part are checked against its content, never the
   filename or the `Content-Type` the client sends.
2. The document row is reserved in the `uploading` state with a
   server-generated id and the opaque key
   `users/{user_id}/{document_id}`, before any byte is written, so an
   interrupted upload stays discoverable.
3. The bytes stream straight into the object store while they are hashed, with
   `storage.UnknownSize` as the size: the limit of `STORAGE_MAX_UPLOAD_BYTES`
   is enforced while the stream is read, so it holds whether or not the client
   declared a length.
4. The stored object is read back through the storage interface in bounded
   chunks and its structure and digest are verified.
5. Only then is the row moved to `upload_status = 'uploaded'` with the measured
   digest, size, media type and extension, and a queued processing job is
   recorded in the same transaction.

Any failure at those steps deletes the object it may have written and marks the
row `failed`, so no record implies a stored file that does not exist and no
object outlives its row. Duplicate uploads are allowed, and each one receives
its own document id and storage key.

An enqueue that fails abandons the upload the same way any other failure does,
and a retried completion cannot enqueue twice, because the unique `document_id`
of `processing_jobs` absorbs the duplicate.

Response status codes:

| Status | Meaning                                                                                |
| ------ | -------------------------------------------------------------------------------------- |
| `201`  | The document is stored; the body carries its metadata, including `upload_status`.      |
| `400`  | The request is not a well-formed single-file upload.                                   |
| `401`  | The request carries no valid session.                                                  |
| `403`  | The state-changing request carries no valid synchronizer token or Origin.               |
| `404`  | No document with that id belongs to the caller.                                        |
| `413`  | The stream passed `STORAGE_MAX_UPLOAD_BYTES`; the row is failed and no object is stored. |
| `415`  | The upload is not a `.pdf`.                                                            |
| `422`  | The content does not match the extension, or the stored structure is invalid.           |
| `500`  | The store or the database failed; the object was removed and the row marked failed.     |

Every failure answers one `{"error": ...}` body that carries none of the
internal detail, and neither the responses nor the log lines carry the
filename, the storage key, or a credential.

### Read a summary

`GET /documents/{id}/summary` returns the current summary of the caller's own
document:

```json
{
  "document_id": "9f8c1f2e-2f0a-4c1b-9f1a-2b3c4d5e6f70",
  "summary": {
    "overview": "The document reports revenue for two quarters.",
    "key_points": ["Quarter one revenue"],
    "important_findings": ["Quarter two revenue"],
    "conclusions": ["Revenue is recorded per quarter."],
    "notable_details": ["Two pages of revenue figures."]
  },
  "created_at": "2026-01-02T03:04:05Z",
  "updated_at": "2026-01-02T03:04:06Z"
}
```

Every one of the five fields is present, and an array that holds no entry is
answered as `[]`. The response carries none of the bookkeeping columns of the
stored row: the provider, the model, the token counts and the generation
duration stay on the server, and so does any failure a summarization run
recorded.

### Download a summary

`GET /documents/{id}/summary/download` answers the same summary as plain text,
one section per field, so a client can hand the text to a reader without
rendering JSON. The text is deterministic: the same summary always renders the
same bytes, and a field whose array holds no entry still carries its heading.

The response carries `Content-Type: text/plain; charset=utf-8`,
`Cache-Control: private, no-store` and a
`Content-Disposition: attachment; filename="..."` whose name is derived from the
sanitized display filename the document was stored with, reduced to the
characters a header value can carry as they are and offered under a `.txt`
extension.

Both summary routes read the stored summary, so a document whose
summarization has not completed yet is answered `404` the same way a document
another user owns is, with `{"error":"summary not found"}`. Ownership is
verified for both the document and its summary row, and neither response
discloses whether the document exists.

## Tests

```bash
go test -p 1 ./...
go test -p 1 ./... -race
go vet ./...
gofmt -l .   # prints nothing when every file is formatted
```

### PostgreSQL integration tests

`internal/platform/auth` and `internal/transport/http` contain integration
tests that need a PostgreSQL database. The database must already exist; the
tests apply the repository migrations to it and truncate the tables they use.

```bash
TEST_DATABASE_URL="postgres://USER:PASSWORD@HOST:5432/DATABASE?sslmode=disable" \
  go test -p 1 ./internal/platform/auth ./internal/transport/http -count=1 -v
```

`-p 1` serializes the packages because they share one test database, and
`-count=1` disables the test cache. These tests are skipped when
`TEST_DATABASE_URL` is not set.

The document upload tests in `internal/transport/http` store real objects and
verify what the store holds, so they also need the storage configuration below
and skip when it is not exported.

The end-to-end extraction tests in the same package follow the
isolated-database pattern instead: every case creates a dedicated database,
applies the repository migrations to it, uploads a PDF through the upload
endpoint, runs one worker pass against it, and drops the database afterwards,
so a pass only ever sees the rows it reserved. They need both the database and
the storage configuration below, and skip when either is not exported.

`internal/platform/database` contains a migration integration test that
applies and rolls back a migration. It creates its own database on the same
server and drops it afterwards, so the role in `TEST_DATABASE_URL` needs
`CREATE DATABASE` rights; the test database named in `TEST_DATABASE_URL` must
still exist because it is the maintenance database used to create it.

`internal/platform/documents` does the same: each of its PostgreSQL integration
tests creates a dedicated database, applies the repository migrations to it,
and drops it afterwards, so those tests never touch the tables the
authentication and HTTP tests truncate. Its upload-recovery tests also need
the storage configuration below, because they confirm an abandoned upload
against a real object store.

`internal/platform/contents` follows the same pattern: each of its PostgreSQL
integration tests creates a dedicated database, applies the repository
migrations to it and drops it afterwards, so it never touches the tables the
authentication and HTTP tests truncate.

### Storage-backed tests

Any test that reaches the object store expects the same storage configuration
the API process uses. Start local MinIO first and export the variables from
[Object storage](#object-storage) for the run:

```bash
STORAGE_ENDPOINT=127.0.0.1:9000 \
STORAGE_ACCESS_KEY=minioadmin \
STORAGE_SECRET_KEY=minioadmin \
STORAGE_BUCKET=documents \
  go test -p 1 ./internal/platform/storage -count=1 -v
```

`internal/platform/storage` contains the object-storage tests. They split into:

- Unit tests that run without MinIO and cover the `ObjectStorage` contract
  against an in-memory fake, the size-limiting reader, and the validation the
  adapter performs before it contacts the store.
- Integration tests against a real MinIO that cover put/get/delete/exists,
  unknown-size streaming over several parts, the aborted oversized upload,
  idempotent deletes, and context cancellation and deadlines.

The CI backend job also runs a MinIO service container on `127.0.0.1:9000` with
`STORAGE_USE_SSL=false` and a PostgreSQL service container, but the workflow file
stores no credentials or identifiers: the MinIO credentials come from the
`STORAGE_ACCESS_KEY` and `STORAGE_SECRET_KEY` repository secrets, the bucket name
from the `STORAGE_BUCKET` repository variable, the test database user and password
from the `TEST_DATABASE_USER` and `TEST_DATABASE_PASSWORD` secrets, and the
database name from the `TEST_DATABASE_NAME` repository variable. CI does not
create the bucket; the storage-backed tests create it themselves when it is
absent.

The integration tests use a unique key prefix per run and delete every object
they create, including the objects of an aborted upload. The CI test step runs
`go test -p 1 ./... -race` because the
integration tests share one test database. `STORAGE_MAX_UPLOAD_BYTES` and
`STORAGE_UPLOAD_STALE_AFTER` fall back to their defaults and do not need to be
exported; the multi-part streaming test skips itself when
`STORAGE_MAX_UPLOAD_BYTES` is set below one part.

## Related documentation

- Routes, API versioning and cookie behaviour: `internal/transport/http/`.
- Stored document summaries and their owner-scoped read: `internal/platform/summaries/`.
- Upload content validation and integrity checks: `internal/validation/`.
- Document metadata, opaque storage keys and upload recovery: `internal/platform/documents/`.
- Extraction results and their ordered chunks: `internal/platform/contents/`.
- Schema: `migrations/` and `docs/database-design-specification.md`.