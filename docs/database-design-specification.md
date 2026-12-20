# Database Design Specification

**Project:** File Ingestion System  
**Version:** 1.0  
**Status:** Approved design baseline  
**Database:** PostgreSQL  
**Migration tool:** Goose  
**Last updated:** 2026-12-16\
**Companion documents:** `PRD.md` (product requirements, v1.0), `phase-one-roadmap.md` (Phase 1 milestone plan, v1.0)

---

## 1. Purpose

This document defines the database structure and the associated data-management rules for the File Ingestion System.

It is the shared reference for backend implementation, frontend integration and independent code review.

Product requirements are defined in `docs/PRD.md` and the Phase 1 milestone sequence in `docs/phase-one-roadmap.md`; both are version 1.0.

All agents must follow this specification when working with database-related functionality.

If an implementation requirement conflicts with this document, the agent must report the discrepancy rather than silently changing the design.

## 2. Database conventions

| Concern | Decision |
|---|---|
| Database | PostgreSQL |
| Go database driver | pgx |
| Connection pooling | pgxpool |
| ORM | None |
| Migration tool | Goose |
| Migration format | SQL |
| Primary key strategy | UUID |
| UUID generation | `gen_random_uuid()` |
| Timestamp storage | `TIMESTAMPTZ` |
| Foreign key deletion behaviour | `ON DELETE RESTRICT` |
| Created timestamps | Database default `now()` |
| Updated timestamps | Database default `now()`, subsequently updated by application code |
| Database triggers | None |
| Lifecycle status columns | One dedicated column per lifecycle, each constrained by its own `CHECK` constraint |
| Migration execution | Explicit, never automatic at application startup |

PostgreSQL is the only database used by the application.

The API and worker processes maintain their own independently configured connection pools.

## 3. Database overview

The database initially consisted of six tables; forward migration `00004_extraction_content_chunks.sql` adds `document_content_chunks`. M5 added three tables for summarization.

| Table | Responsibility |
|---|---|
| `users` | Registered user accounts |
| `sessions` | Authenticated sessions and CSRF protection |
| `documents` | Uploaded document metadata and lifecycle state |
| `document_contents` | One extraction result per document: extracted text chunks and extraction metadata |
| `document_content_chunks` | Ordered extraction text chunks, one row per chunk |
| `processing_jobs` | Durable asynchronous document-processing jobs |
| `document_cleanup_jobs` | Durable document-storage cleanup jobs |
| `document_summaries` | Final validated structured summary per document |
| `summarization_runs` | One run per processing job; tracks attempt, status, content fingerprint |
| `section_summaries` | Intermediate section summaries per run, one row per section |

The `documents` table carries three independent lifecycle columns: `upload_status`, `processing_status` and `deletion_status`. Each lifecycle is tracked separately, and deletion is never represented as a value in an upload or processing status column.

### 3.1 Entity relationships

| Parent table | Child table | Relationship |
|---|---|---|
| `users` | `sessions` | One-to-many |
| `users` | `documents` | One-to-many |
| `documents` | `document_contents` | One-to-zero-or-one |
| `documents` | `document_content_chunks` | One-to-many |
| `documents` | `processing_jobs` | One-to-one |
| `documents` | `document_cleanup_jobs` | One-to-zero-or-one |
| `documents` | `document_summaries` | One-to-zero-or-one |
| `documents` | `summarization_runs` | One-to-many |
| `processing_jobs` | `summarization_runs` | One-to-one |
| `summarization_runs` | `section_summaries` | One-to-many |

Every foreign key uses `ON DELETE RESTRICT`.

Document and user deletion are managed explicitly by application workflows rather than cascading database deletion.

---

# 4. Table specifications

## 4.1 users

Stores registered user accounts and their acknowledgement of the AI processing notice.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `id` | UUID | No | `gen_random_uuid()` | Primary key |
| `email` | VARCHAR(255) | No | None | Case-insensitive unique index |
| `password_hash` | TEXT | No | None | Argon2id password hash |
| `email_verified_at` | TIMESTAMPTZ | Yes | `NULL` | Records email ownership verification |
| `ai_processing_notice_version` | TEXT | Yes | `NULL` | Version of the AI processing notice acknowledged by the user |
| `ai_processing_notice_acknowledged_at` | TIMESTAMPTZ | Yes | `NULL` | Timestamp when the user acknowledged the notice |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |
| `updated_at` | TIMESTAMPTZ | No | `now()` | Updated by application code |

The `email_verified_at` column records email ownership verification. It is `NULL` until the address is verified; no verification flow is implemented yet.

**Indexes and constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (id)` |
| Email uniqueness | Unique index on `LOWER(email)` |
| AI notice acknowledgement pairing | Both acknowledgement columns must be `NULL`, or both must be non-`NULL` |

The pairing constraint is:

```sql
CONSTRAINT users_ai_processing_notice_pairing_check CHECK (
    (ai_processing_notice_version IS NULL
     AND ai_processing_notice_acknowledged_at IS NULL)
    OR
    (ai_processing_notice_version IS NOT NULL
     AND ai_processing_notice_acknowledged_at IS NOT NULL)
)
```

The database does not enforce a non-empty notice version. Application-level validation is responsible for validating the version before recording an acknowledgement.

**Email handling**

- Trim leading and trailing whitespace.
- Lowercase the entire email address before storage.
- Validate email syntax using a reliable library.
- Do not remove plus-addressing tags.
- Do not apply provider-specific transformations.

**Password handling**

Passwords are hashed using Argon2id.

| Parameter | Value |
|---|---:|
| Memory | 19 MiB |
| Iterations | 2 |
| Parallelism | 1 |
| Salt length | 16 bytes |
| Output length | 32 bytes |

These parameters must be benchmarked on deployment hardware before production.

**Password policy**

| Rule | Requirement |
|---|---|
| Minimum length | 15 characters |
| Maximum length | 128 characters |
| Character requirements | No mandatory character classes |
| Spaces | Allowed |
| Passphrases | Allowed |
| Periodic password changes | Not required |
| Truncation | Never allowed |

**AI processing acknowledgement**

Two additional fields were approved for recording acknowledgement of the AI-processing notice:

| Column | Proposed PostgreSQL type | Nullability | Purpose |
|---|---|---|---|
| `ai_processing_notice_version` | TEXT | Nullable | Version of the notice acknowledged |
| `ai_processing_notice_acknowledged_at` | TIMESTAMPTZ | Nullable | Time of acknowledgement |

The exact SQL types and constraints for these two fields remain to be confirmed before the initial migration is finalised.

These fields must not be silently omitted from the eventual schema.

## 4.2 sessions

Stores authenticated sessions.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `id` | UUID | No | `gen_random_uuid()` | Primary key |
| `user_id` | UUID | No | None | FK to `users.id` |
| `token_hash` | TEXT | No | None | Unique |
| `csrf_token_hash` | TEXT | No | None | Hash of synchronizer token |
| `expires_at` | TIMESTAMPTZ | No | None | Absolute expiration |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |
| `last_seen_at` | TIMESTAMPTZ | No | `now()` | Last activity |
| `revoked_at` | TIMESTAMPTZ | Yes | NULL | Revocation timestamp |

**Indexes and constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (id)` |
| User relationship | FK `user_id` references `users(id)` |
| Token uniqueness | Unique index on `token_hash` |
| User lookup | Index on `user_id` |
| Expiration lookup | Index on `expires_at` |

**Session behaviour**

| Concern | Decision |
|---|---|
| Cookie name | `__Host-session` |
| HttpOnly | Enabled |
| Secure | Enabled in production |
| SameSite | Lax |
| Path | `/` |
| Domain | Not set |
| Browser lifetime | 30 days |
| Absolute session lifetime | 30 days |
| Inactivity expiration | 7 days |
| Simultaneous sessions | Allowed |
| Logout | Revokes only the current session |
| Token storage | SHA-256 hash only |

The raw session token is never stored in PostgreSQL.

**CSRF protection**

- Generate a cryptographically random synchronizer token per session.
- Store only its hash.
- Return the raw token through a dedicated endpoint.
- Require `X-CSRF-Token` on state-changing requests.
- Validate the token against the stored hash.
- Validate request Origin as an additional safeguard.
- `GET`, `HEAD` and `OPTIONS` must not modify state.

**Session maintenance**

- Update `last_seen_at` at most once every five minutes.
- Reject revoked, absolutely expired and inactivity-expired sessions immediately.
- Run cleanup every 24 hours in bounded batches.
- Authentication must not depend on the cleanup process.

## 4.3 documents

Stores uploaded document metadata and upload, processing and deletion lifecycle state.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `id` | UUID | No | `gen_random_uuid()` | Primary key |
| `user_id` | UUID | No | None | FK to `users.id` |
| `original_filename` | VARCHAR(255) | No | None | Original display filename |
| `storage_key` | TEXT | No | None | Unique storage identifier |
| `mime_type` | VARCHAR(127) | No | None | Validated media type |
| `file_extension` | VARCHAR(10) | No | None | Validated extension |
| `file_size_bytes` | BIGINT | No | None | Must be greater than zero |
| `sha256` | TEXT | No | None | File SHA-256 checksum |
| `upload_status` | VARCHAR(20) | No | `uploading` | Upload lifecycle state; see allowed upload states |
| `processing_status` | VARCHAR(20) | No | `pending` | Processing lifecycle state; see allowed processing states |
| `deletion_status` | VARCHAR(20) | No | `active` | Deletion lifecycle state; independent of upload and processing |
| `completed_at` | TIMESTAMPTZ | Yes | NULL | Successful completion time |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |
| `updated_at` | TIMESTAMPTZ | No | `now()` | Updated by application code |

**Indexes and constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (id)` |
| User relationship | FK `user_id` references `users(id)` |
| Storage uniqueness | Unique constraint on `storage_key` |
| File size | CHECK `file_size_bytes > 0` |
| Upload status | CHECK `upload_status IN ('uploading', 'uploaded', 'failed')` |
| Processing status | CHECK `processing_status IN ('pending', 'extracting', 'summarizing', 'completed', 'failed')` |
| Deletion status | CHECK `deletion_status IN ('active', 'deleting')` |
| History lookup | Composite index on `(user_id, processing_status, completed_at DESC)` |

**Allowed upload states**

| State | Meaning |
|---|---|
| `uploading` | Upload received and not yet validated or stored |
| `uploaded` | Upload validated and stored in object storage |
| `failed` | Upload rejected or aborted; no usable object exists |

A processing job may only be created or claimed for a document whose `upload_status` is `uploaded`. While `upload_status` is `uploading` or `failed`, the document is not eligible for processing and must not have a processing job. `processing_status = 'pending'` is only the initial placeholder for a document that is not yet eligible for processing; it never grants eligibility.

**Allowed processing states**

| State | Meaning |
|---|---|
| `pending` | Initial placeholder set when the document row is created; the document becomes eligible for processing only once `upload_status` is `uploaded` |
| `extracting` | Text extraction in progress |
| `summarizing` | Summarisation in progress |
| `completed` | Extraction and summarisation succeeded |
| `failed` | Processing failed permanently or after all attempts were exhausted |

**Allowed deletion states**

| State | Meaning |
|---|---|
| `active` | No deletion requested |
| `deleting` | Deletion requested and cleanup pending |

Deletion is an independent lifecycle concern. It is never a value in `upload_status` or `processing_status`, and neither status column changes because a document is being deleted.

**State transitions**

- `upload_status`: `uploading` -> `uploaded`, or `uploading` -> `failed`. `uploaded` and `failed` are terminal; an existing document never returns to `uploading`.
- `processing_status`: `pending` -> `extracting` -> `summarizing` -> `completed`, with `extracting` -> `failed` and `summarizing` -> `failed`. `completed` and `failed` are terminal; a document never returns to `pending`. A document whose `upload_status` is `uploading` or `failed` stays on the `pending` placeholder and never enters a transition.
- `deletion_status`: `active` -> `deleting`. `deleting` ends when the document row is deleted.

**Lifecycle invariants**

- `processing_status = 'pending'` is the initial placeholder for every new document row, including a document that is not yet eligible for processing. It is not, by itself, evidence of eligibility.
- `completed_at` is set only when `processing_status` becomes `completed`.
- `deletion_status` is orthogonal to both status columns: a document may be `uploaded` or `completed` and `deleting` at the same time, and the deletion workflow does not modify `upload_status` or `processing_status`.
- Workers must verify `deletion_status` is `active` and that they hold the current lease token before committing processing results.

**Deletion interactions**

- User deletion and retention overflow set `deletion_status` to `deleting` and create a durable cleanup job in the same transaction.
- A document in `deleting` is excluded from library, processing and retention flows, while its stored status values remain readable for diagnostics.
- If object deletion fails, the document remains in `deleting` and cleanup is retried; the status columns are not modified.
- After the ordered deletion transaction commits, the document row is removed, so no terminal deletion state is stored.

**Upload rules**

| Concern | Decision |
|---|---|
| Maximum upload size | 25 MB |
| Files per upload request | One |
| Duplicate uploads | Allowed |
| Supported extensions | `.pdf` |
| Original filename | Preserved for display and downloads |
| Internal storage key | Unique and independent of original filename |

The backend must validate uploaded content rather than trusting the browser-provided filename or MIME type.

Every upload receives its own document ID and storage key, including duplicate uploads.

**Completion timestamp**

`completed_at` is set only after both extraction and summarisation succeed.

It is the source of truth for document retention and history ordering.

## 4.4 document_contents

Stores the extraction result of a document: the extraction metadata and, in `document_content_chunks`, the ordered text chunks.

There is one extraction result per document. Summaries are stored in `document_summaries`, and source references are the chunk `page_number` values.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `document_id` | UUID | No | None | Primary key and FK to `documents.id` |
| `extractor` | VARCHAR(64) | No | None | Identifier of the extractor that produced the result, for example `pdf` |
| `page_count` | INTEGER | No | None | Pages read by the extractor, must be positive |
| `chunk_count` | INTEGER | No | None | Stored chunks for the document, may be zero |
| `character_count` | INTEGER | No | None | Total characters across all chunks, may be zero |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |
| `updated_at` | TIMESTAMPTZ | No | `now()` | Updated by application code |

**Constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (document_id)` |
| Document relationship | FK `document_id` references `documents(id)` |
| Page count | CHECK `page_count > 0` |
| Chunk count | CHECK `chunk_count >= 0` |
| Character count | CHECK `character_count >= 0` |

There can be at most one content record per document.

The `extracted_text`, `summary` and `source_references` columns no longer live in this table. The extracted text is stored in `document_content_chunks`, summaries are stored in `document_summaries`, and source references are the chunk `page_number` values.

A content record is created when extraction succeeds, before summarisation runs, in the same transaction that moves the document to `summarizing` until summarisation completes. The transaction verifies ownership, `upload_status = 'uploaded'`, processing eligibility, `deletion_status = 'active'`, and the current `running` processing job's lease token before replacing the result and updating the status. A stale worker or a document marked for deletion writes neither content nor status, and a database failure rolls the replacement and transition back.

A retry replaces the previous result transactionally: the repository deletes the previous chunks and the previous result row and inserts the new result and its chunks in one transaction, so duplicate or partial results are impossible.

### 4.4.1 document_content_chunks

Stores the ordered chunks of one extraction result, one row per chunk.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `id` | UUID | No | `gen_random_uuid()` | Primary key |
| `document_id` | UUID | No | None | FK to `documents.id` |
| `chunk_index` | INTEGER | No | None | One-based position of the chunk in reading order |
| `page_number` | INTEGER | Yes | `NULL` | Source page for paged formats such as PDF |
| `text` | TEXT | No | None | Extracted text of the chunk, may be empty for a text-free page |
| `character_count` | INTEGER | No | None | Characters in this chunk |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |

**Constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (id)` |
| Document relationship | FK `document_id` references `documents(id)` |
| Chunk uniqueness | UNIQUE `(document_id, chunk_index)` |
| Chunk index | CHECK `chunk_index >= 1` |
| Character count | CHECK `character_count >= 0` |

Chunks are read and written ordered by `chunk_index`.

For paged formats such as PDF, `page_number` is the source reference of the chunk. One chunk is stored per page, the page boundaries and their order are preserved, and a page without extractable text keeps its chunk with empty `text`. Formats without pages store `page_number` as `NULL` and number their chunks consecutively from one.

An extraction that produces no text stores a result row with `chunk_count` zero and no chunk rows.

A chunk belongs to exactly one document, and a document has zero or more chunks. A document with stored chunks cannot be deleted until the chunks are removed.

No additional indexes are required initially.

## 4.5 processing_jobs

Stores durable asynchronous document-processing jobs.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `id` | UUID | No | `gen_random_uuid()` | Primary key |
| `document_id` | UUID | No | None | Unique FK to `documents.id` |
| `status` | VARCHAR(20) | No | `queued` | Job status |
| `attempts` | INTEGER | No | `0` | Must be non-negative |
| `max_attempts` | INTEGER | No | `3` | Must be positive |
| `available_at` | TIMESTAMPTZ | No | `now()` | Earliest eligible execution |
| `lease_expires_at` | TIMESTAMPTZ | Yes | NULL | Current lease expiration |
| `lease_token` | UUID | Yes | NULL | Worker fencing token |
| `last_error` | TEXT | Yes | NULL | Most recent error |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |
| `updated_at` | TIMESTAMPTZ | No | `now()` | Updated by application code |

**Indexes and constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (id)` |
| Document uniqueness | Unique constraint on `document_id` |
| Document relationship | FK `document_id` references `documents(id)` |
| Status | CHECK status in `queued`, `running`, `completed`, `failed` |
| Attempts | CHECK `attempts >= 0` |
| Maximum attempts | CHECK `max_attempts > 0` |
| Attempt boundary | CHECK `attempts <= max_attempts` |
| Queued-job lookup | Partial index on `available_at` WHERE status is `queued` |
| Running-job recovery | Partial index on `lease_expires_at` WHERE status is `running` |

One logical processing job exists per document. Retries reuse the same record.

**Job execution rules**

| Concern | Decision |
|---|---|
| Maximum attempts | 3, including initial attempt |
| Default processing concurrency | 2 |
| Claim mechanism | `FOR UPDATE SKIP LOCKED` |
| Lease duration | 2 minutes |
| Lease renewal | Every 30 seconds |
| Fencing | UUID lease token |
| Execution model | At-least-once |
| Recovery scan interval | 30 seconds |
| Recovery batch size | Up to 50 |

A worker increments `attempts` when it successfully claims a job.

A crashed worker consumes an attempt.

**Retry schedule**

| Failed attempt | Next retry |
|---|---|
| First | 30 seconds |
| Second | 2 minutes |
| Third | No further retry |

All timings and concurrency settings are configurable.

**Job claiming**

1. Start a short database transaction.
2. Select an eligible queued job - one whose document's `upload_status` is `uploaded` and whose `deletion_status` is `active` - using `FOR UPDATE SKIP LOCKED`.
3. Change its status to `running`.
4. Increment its attempt count.
5. Assign a fresh lease token and expiration.
6. Commit.
7. Perform extraction and summarisation outside the transaction.

**Successful completion**

The success transaction must:

1. Lock the document.
2. Verify that `deletion_status` is `active`.
3. Verify the worker's lease token.
4. Save the extraction content at extraction completion: the extraction result and its chunks, as one transactional replacement committed together with the transition to `summarizing` after the ownership, upload, deletion, eligibility and current running job lease guards pass.
5. Save the summarization result: upsert the `document_summaries` row with the validated structured summary, provider, model, token usage, generation duration, and `status = 'completed'`.
6. Set `processing_status` to `completed`.
7. Set `completed_at`.
8. Mark the job completed.
9. Mark the summarization run `completed`.
10. Enforce five-document retention.
11. Create cleanup jobs for documents that exceed retention.
12. Commit atomically.

Steps 4, 5 and 9 are implemented in M4 and M5. A document whose extraction succeeds moves to `processing_status = 'summarizing'` and reaches `completed` only after summarisation succeeds. `completed` and `completed_at` are set only after both extraction and summarisation succeed.

**Failure**

- Verify the current lease token.
- Record the error.
- Retry when the failure is retryable and attempts remain.
- Mark the job `failed` and the active document's `processing_status` `failed` on a permanent failure without consuming the remaining attempts.
- Mark the job `failed` and the active document's `processing_status` `failed` when attempts are exhausted.
- Clear the lease.
- Prevent stale workers from updating the record.

Expired running jobs are recovered in batches of up to 50.

Jobs with no remaining attempts are marked failed rather than remaining stuck in `running`. Permanent failures are marked failed immediately and schedule no further attempt.

## 4.6 document_cleanup_jobs

Stores durable object-storage cleanup jobs.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `id` | UUID | No | `gen_random_uuid()` | Primary key |
| `document_id` | UUID | No | None | Unique FK to `documents.id` |
| `storage_key` | TEXT | No | None | Original object-storage key |
| `attempts` | INTEGER | No | `0` | Number of cleanup attempts |
| `available_at` | TIMESTAMPTZ | No | `now()` | Earliest eligible execution |
| `last_error` | TEXT | Yes | NULL | Most recent cleanup error |
| `status` | VARCHAR(20) | No | `queued` | Cleanup status |
| `lease_expires_at` | TIMESTAMPTZ | Yes | NULL | Lease expiration |
| `lease_token` | UUID | Yes | NULL | Worker fencing token |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |
| `updated_at` | TIMESTAMPTZ | No | `now()` | Updated by application code |

**Indexes and constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (id)` |
| Document uniqueness | Unique constraint on `document_id` |
| Document relationship | FK `document_id` references `documents(id)` |
| Status | CHECK status in `queued`, `running` |
| Attempts | CHECK `attempts >= 0` |
| Queued cleanup lookup | Partial index on `available_at` WHERE status is `queued` |
| Running cleanup recovery | Partial index on `lease_expires_at` WHERE status is `running` |

One cleanup job exists per document.

The storage key is copied into the cleanup job so the deletion target remains available throughout the cleanup process.

**Cleanup execution rules**

| Concern | Decision |
|---|---|
| Default cleanup concurrency | 1 |
| Retry policy | Indefinite |
| Backoff base | 30 seconds |
| Backoff maximum | 1 hour |
| Jitter | Enabled |
| Lease duration | 2 minutes |
| Lease renewal | Every 30 seconds |
| Recovery interval | 30 seconds |
| Recovery batch size | Up to 50 |
| Already absent object | Treated as successfully deleted |

Cleanup jobs have no maximum attempt count.

**Cleanup lifecycle**

1. Set the document's `deletion_status` to `deleting`.
2. Create a cleanup job in the same database transaction.
3. Delete the original object from MinIO or S3 outside the database transaction.
4. Start a new database transaction.
5. Lock the cleanup job and verify the lease token.
6. Delete `section_summaries` for the document's summarization runs.
7. Delete `summarization_runs` for the document.
8. Delete `document_summaries` for the document.
9. Delete `document_content_chunks`.
10. Delete `document_contents`.
11. Delete `processing_jobs`.
12. Delete `document_cleanup_jobs`.
13. Delete `documents`.
14. Commit.

If object deletion fails, the document remains in `deletion_status = 'deleting'` and cleanup is retried. Its `upload_status` and `processing_status` are not modified.

If the database transaction fails after object deletion, the cleanup job remains available for recovery. An already-absent object is treated as successfully deleted.

---

## 4.7 document_summaries

Stores the final validated structured summary for a document, separate from extraction content and processing jobs.

There is at most one summary per document. A failed regeneration never overwrites an existing successful summary.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `document_id` | UUID | No | None | Primary key and FK to `documents.id` |
| `summary_jsonb` | JSONB | No | None | Validated structured summary: overview, key_points, important_findings, conclusions, notable_details |
| `provider` | VARCHAR(64) | No | None | Provider identifier, e.g., `openrouter` |
| `model` | VARCHAR(128) | No | None | Model name used for generation |
| `input_tokens` | INTEGER | Yes | NULL | Input tokens consumed |
| `output_tokens` | INTEGER | Yes | NULL | Output tokens generated |
| `total_tokens` | INTEGER | Yes | NULL | Total tokens (input + output) |
| `generation_duration_ms` | BIGINT | No | None | Total generation duration in milliseconds |
| `status` | VARCHAR(20) | No | None | CHECK `status IN ('completed', 'failed')` |
| `error_message` | TEXT | Yes | NULL | Error if status is failed |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |
| `updated_at` | TIMESTAMPTZ | No | `now()` | Updated by application code |

**Constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (document_id)` |
| Document relationship | FK `document_id` references `documents(id)` ON DELETE RESTRICT |
| Status | CHECK `status IN ('completed', 'failed')` |

**Structured summary JSONB schema (application-validated)**

```json
{
  "overview": "string",
  "key_points": ["string"],
  "important_findings": ["string"],
  "conclusions": ["string"],
  "notable_details": ["string"]
}
```

All fields are required. Arrays may be empty but must be present. Application-level validation normalizes whitespace, drops blank entries, and deduplicates entries before persistence, and enforces a maximum of 100 entries per array field, counted after normalization.

## 4.8 summarization_runs

Tracks one summarization attempt per processing job. Retries resume the same run, reusing its contiguous completed section prefix when the content fingerprint matches.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `id` | UUID | No | `gen_random_uuid()` | Primary key |
| `document_id` | UUID | No | None | FK to `documents.id` |
| `processing_job_id` | UUID | No | None | Unique FK to `processing_jobs.id`; one run per job |
| `attempt` | INTEGER | No | None | Processing job attempt number this run belongs to |
| `status` | VARCHAR(20) | No | `running` | CHECK `status IN ('running', 'completed', 'failed')` |
| `content_fingerprint` | TEXT | No | None | Hash of ordered chunk texts to detect content changes across retries |
| `started_at` | TIMESTAMPTZ | No | `now()` | Run start timestamp |
| `completed_at` | TIMESTAMPTZ | Yes | NULL | Run completion timestamp |
| `error_message` | TEXT | Yes | NULL | Error if status is failed |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |
| `updated_at` | TIMESTAMPTZ | No | `now()` | Updated by application code |

**Indexes and constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (id)` |
| Document relationship | FK `document_id` references `documents(id)` ON DELETE RESTRICT |
| Job relationship | FK `processing_job_id` references `processing_jobs(id)` ON DELETE RESTRICT |
| Job uniqueness | UNIQUE `processing_job_id` |
| Status | CHECK `status IN ('running', 'completed', 'failed')` |
| Attempt boundary | CHECK `attempt >= 1` |

**Content fingerprint**

The content fingerprint is a hash (e.g., SHA-256 hex) of the concatenated chunk texts in `chunk_index` order, computed when the run is created. If a retry loads chunks with a different fingerprint, the run's existing sections are discarded and summarization restarts cleanly.

## 4.9 section_summaries

Stores intermediate section summaries for a summarization run, one row per section, in order.

| Column | PostgreSQL type | Nullable | Default | Constraints / notes |
|---|---|---|---|---|
| `id` | UUID | No | `gen_random_uuid()` | Primary key |
| `summarization_run_id` | UUID | No | None | FK to `summarization_runs.id` |
| `section_index` | INTEGER | No | None | One-based position of the section in processing order |
| `source_chunk_indices` | INTEGER[] | No | None | Indices of `document_content_chunks.chunk_index` covered by this section |
| `summary_text` | TEXT | No | None | Summary text for this section |
| `input_tokens` | INTEGER | Yes | NULL | Input tokens for this section's provider call |
| `output_tokens` | INTEGER | Yes | NULL | Output tokens for this section's provider call |
| `created_at` | TIMESTAMPTZ | No | `now()` | Creation timestamp |

**Indexes and constraints**

| Name / purpose | Definition |
|---|---|
| Primary key | `PRIMARY KEY (id)` |
| Run relationship | FK `summarization_run_id` references `summarization_runs(id)` ON DELETE RESTRICT |
| Section uniqueness | UNIQUE `(summarization_run_id, section_index)` |
| Section index | CHECK `section_index >= 1` |

Sections are appended only as the next contiguous `section_index` for the run. Out-of-order or duplicate appends are rejected. Sections load ordered by `section_index`.

---

# 5. Document retention

The system retains a maximum of five completed documents per user account.

| Rule | Behaviour |
|---|---|
| Maximum completed documents | 5 |
| Scope | Per user account, across all devices |
| Ordering | `completed_at DESC`, then `id DESC` |
| Source of completion time | `completed_at` |
| Oldest document after sixth completion | Permanently deleted |
| `processing_status = 'failed'` documents | Do not count |
| Documents not yet `completed` | Do not count |
| Cleanup mechanism | Durable cleanup jobs |

**Transactional enforcement**

When a document completes:

1. Begin a transaction.
2. Lock the owning user row using `SELECT ... FOR UPDATE`.
3. Verify that `deletion_status` is `active`.
4. Verify that the worker holds the valid lease token.
5. Save the extraction content.
6. Save the summarization result (upsert `document_summaries`).
7. Set the document's `processing_status` and the job status to `completed`.
8. Set `completed_at`.
9. Identify completed documents exceeding the retention limit.
10. Set excess documents' `deletion_status` to `deleting`.
11. Create cleanup jobs in the same transaction.
12. Commit.

The user-row lock serialises concurrent completion transactions so the retention limit cannot be exceeded.

---

# 6. Deletion and ownership

Users can permanently delete their own documents.

| Concern | Decision |
|---|---|
| Recycle bin | Not supported |
| Restoration | Not supported |
| User account deletion | Deferred |
| Document ownership | Required |
| Storage cleanup | Durable background process |
| Database deletion | Explicit ordered transaction |

All protected document operations must verify ownership.

Every user sees only their own documents.

User-initiated document deletion is part of the Phase 1 release. User account deletion is not part of the initial release and remains deferred.

Active processing workers must not recreate deleted content. Workers must verify `deletion_status` and lease ownership before committing results.

---

# 7. Database migrations

| Concern | Decision |
|---|---|
| Tool | Goose |
| Migration format | SQL |
| Initial migration | `00001_initial_schema.sql` |
| Migration structure | `Up` and `Down` |
| Execution | Explicit CLI operation |
| API startup | Does not run migrations |
| Worker startup | Does not run migrations |
| Development rollback | Allowed |
| Production rollback | Avoid data-destructive rollback |
| Production corrections | New forward migration |

The initial migration creates all six tables in dependency order.

Future schema changes must use separate versioned migrations.

Before production migrations that could affect data:

- Back up the database.
- Test the migration on staging.
- Verify the resulting schema.
- Prefer corrective forward migrations in production.

No ORM or automatic schema synchronisation is permitted.

## 7.1 Upload, processing and deletion state separation

`00001_initial_schema.sql` was applied with a single `documents.status` column. That column is replaced by `upload_status`, `processing_status` and `deletion_status` through a new forward migration. Applied migrations are never edited.

The migration must:

1. Add the three columns as `NOT NULL` with their defaults (`uploading`, `pending`, `active`).
2. Backfill them from the existing `status` value using the mapping below.
3. Add the three `CHECK` constraints defined in section 4.3.
4. Replace `documents_user_id_status_completed_at_idx` with `(user_id, processing_status, completed_at DESC)`.
5. Drop the `status` column and its former `CHECK` constraint.

Backfill mapping for existing rows:

| Existing `status` | `upload_status` | `processing_status` | `deletion_status` | Basis |
|---|---|---|---|---|
| `pending` | `uploaded` | `pending` | `active` | Legacy meaning: uploaded and awaiting processing |
| `processing` | `uploaded` | `extracting` | `active` | Deterministic earliest-stage placeholder; the stage in progress was never recorded |
| `completed` | `uploaded` | `completed` | `active` | Legacy meaning: extraction and summarisation succeeded |
| `failed` | `uploaded` | `failed` | `active` | Legacy meaning: processing permanently failed |
| `deleting` | `uploaded` | `pending` | `deleting` | Placeholder; the pre-deletion processing state was overwritten and is unrecoverable |

What the backfill can recover, and what it cannot:

- `upload_status = 'uploaded'` is recoverable for every legacy row. The legacy schema had no `uploading` state, so a `documents` row existed only after an upload had completed, and a document under deletion had a stored object and a cleanup job holding its `storage_key`.
- A legacy `deleting` row recorded only the fact of deletion. The single `status` column was overwritten when deletion began and the prior processing state was retained nowhere, so the backfill writes the `pending` placeholder. The value carries no historical meaning: the cleanup lifecycle deletes the row after removing the object, and no processing job may be created or claimed while `deletion_status` is `deleting`.
- A legacy `processing` row recorded that processing was in progress, but not the stage. `extracting` is written as the deterministic earliest-stage placeholder. The document's `processing_jobs` row carries the authoritative job state (`status`, `attempts` and lease), which the worker's recovery logic uses; the placeholder does not drive behaviour.
- No application code currently creates or reads these tables, so no legacy `deleting` rows exist in any environment. The mapping is defined so the migration is correct, not in anticipation of live data.

The `Down` migration must reconstruct `status` from the three columns before dropping them. The mapping is lossy where the original state cannot be derived:

| `upload_status` | `processing_status` | `deletion_status` | Reconstructed `status` |
|---|---|---|---|
| `uploading` | any | `active` | `pending` |
| `failed` | any | `active` | `failed` |
| `uploaded` | `pending` | `active` | `pending` |
| `uploaded` | `extracting` or `summarizing` | `active` | `processing` |
| `uploaded` | `completed` | `active` | `completed` |
| `uploaded` | `failed` | `active` | `failed` |
| any | any | `deleting` | `deleting` |

A backfilled `deleting` row reconstructs to `deleting` regardless of its placeholder `processing_status`, so the round trip implies no historical processing state.

Application code, queries and tests that reference `documents.status` must be updated as part of the same change. Migrations are run explicitly with `go tool goose` and never at application startup.

## 7.2 Extraction content storage

`00004_extraction_content_chunks.sql` reshapes extraction content storage per the approved M4 design: `document_contents` keeps one row per document and carries the extraction metadata, and `document_content_chunks` stores the ordered chunks. The `Down` section restores the previous shape and is intended for development rollback only.

## 7.3 Summarization storage

Forward migration `00005_summarization_tables.sql` adds `document_summaries`, `summarization_runs`, and `section_summaries` per the approved M5 design. The `Down` section drops the three tables and is intended for development rollback only.

---

# 8. PostgreSQL connection management

| Concern | Decision |
|---|---|
| Go driver | `github.com/jackc/pgx/v5` |
| Connection pool | `pgxpool` |
| API pool | Independently managed |
| Worker pool | Independently managed |
| Database verification | Explicit connectivity check |
| Shutdown | Gracefully close pool |

Connection configuration is supplied through the existing central configuration package.

Database connection URLs must never be logged with credentials or other sensitive information.

---

# 9. Worker and notification behaviour

PostgreSQL is the durable source of truth for job state.

`LISTEN/NOTIFY` may be used to wake workers when new jobs become available.

However:

- Notifications are not durable.
- Workers must recover missed notifications.
- Workers must inspect the jobs table.
- Worker restarts must not lose jobs.
- Job claiming must use `FOR UPDATE SKIP LOCKED`.

The system must remain correct even when notifications are missed.

---

# 10. Rules for implementation agents

All agents must follow these rules when working with database-related functionality.

| Rule | Requirement |
|---|---|
| Schema changes | Must follow this specification |
| New tables | Require explicit approval |
| New columns | Require explicit approval |
| Changed column types | Require explicit approval |
| Changed constraints | Require explicit approval |
| Changed relationships | Require explicit approval |
| ORM introduction | Not permitted |
| Automatic migrations | Not permitted |
| Business logic in migrations | Not permitted |
| Unapproved schema changes | Must be reported, not implemented |

The frontend agent should treat this document as a database-domain reference, not permission to access PostgreSQL directly.

The frontend communicates with the backend API. It must never connect directly to the database.

The reviewer must use this document as a reference when reviewing schema migrations, database queries and lifecycle-related implementation.

---

# 11. Outstanding decisions

The following details are not fully specified and must not be silently invented.

| Item | Outstanding detail |
|---|---|
| AI acknowledgement columns | Confirm exact SQL types and constraints |
| Session cleanup | Exact batch size |
| Database pool sizing | Deployment-specific pool limits |
| Job notification | Exact `LISTEN/NOTIFY` implementation |
| Deployment | Production PostgreSQL hosting and operational configuration |

These are not reasons to delay unrelated implementation work. Resolve each when the relevant feature is implemented.

---

# 12. Change management

This document is the shared database design baseline.

When an approved design changes:

1. Discuss the proposed change.
2. Obtain explicit approval.
3. Update this document.
4. Record the change in Git history.
5. Implement the change through a new migration where necessary.
6. Ensure affected agents use the updated version.

No agent may silently treat an implementation preference as an approved database design change.

**Revision history**

| Version | Date | Change |
|---|---|---|
| 1.0 | December 2026 | Initial approved baseline |
| 1.0 | 2026-12-10 | Replaced `documents.status` with `upload_status`, `processing_status` and `deletion_status`, keeping deletion independent of both status columns (project-owner approved; aligns the schema with the PRD Phase 1 state separation) |
| 1.0 | 2026-12-12 | Reshaped extraction content storage: `document_contents` now holds one extraction-only result per document with extraction metadata, and the new `document_content_chunks` table stores the ordered chunks, so extraction results are stored independently of summarisation (project-owner approved for M4) |
| 1.0 | 2026-12-13 | Added M5 summarization tables: `document_summaries`, `summarization_runs`, `section_summaries`; updated processing completion, cleanup lifecycle, and outstanding decisions (project-owner approved for M5) |
| 1.0 | 2026-12-13 | Confirmed the maximum of 100 entries per structured summary array field, counted after normalization (project-owner approved for M5) |
| 1.0 | 2026-12-16 | Reconciled documentation with delivered M5 behavior and approved M6 scope; clarified stored content separation (no schema change) |

**End of specification.**
