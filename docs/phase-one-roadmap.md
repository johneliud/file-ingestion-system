# Phase 1 Roadmap - Document Ingestion & AI Summarization

**Version:** 1.0
**Project:** File Ingestion System  
**PRD Reference:** [File Ingestion System PRD](PRD.md) (v1.0)  
**Status:** M0-M6 completed; M7 active; M8 upcoming\
**Last Updated:** 2026-12-19

---

## 1. Phase 1 Objective

Deliver a complete, secure document-ingestion and AI-summarization application using the simplest architecture that satisfies the product requirements.

Users should be able to register, authenticate, upload supported documents, track processing progress, view AI-generated summaries, and download those summaries.

Phase 1 establishes the foundation for future support of larger files, resumable uploads, and rich media processing.

Refer to the authoritative PRD v1.0 (`PRD.md`) for detailed product requirements and approved architectural decisions.

## 2. Milestone Overview

| Milestone | Name | Status |
|---|---|---|
| M0 | Repository Foundation | Completed |
| M1 | Backend Foundation | Completed |
| M2 | Authentication & Account Management | Completed |
| M3 | Document Uploads & Storage | Completed |
| M4 | Document Text Extraction | Completed |
| M5 | AI Summarization | Completed |
| M6 | Frontend Document Experience | Completed |
| M7 | Processing Lifecycle & Reliability | Active |
| M8 | Phase 1 Completion & Production Readiness | Upcoming |

Milestone completion must be based on verified acceptance criteria, not merely implementation activity.

## 3. Completed Milestones

### M0 - Repository Foundation

**Objective:** Establish a clean, maintainable project foundation.

Completed work:
- Established repository structure and project conventions.
- Created root, backend, and frontend agent guidance.
- Scaffolded the Go backend and Angular frontend.
- Established initial documentation and development tooling.

### M1 - Backend Foundation

**Objective:** Establish the backend infrastructure required for subsequent product development.

Completed work:
- Go backend configuration and environment management.
- PostgreSQL integration and database migrations.
- Structured logging.
- API and background-worker entrypoints.
- HTTP server foundation.
- Health endpoints.

### M2 - Authentication & Account Management

**Objective:** Establish secure user registration and authenticated access to private workspaces.

Completed work:
- User registration and login.
- Session-based authentication.
- CSRF protection.
- Authentication middleware.
- LimenAuth integration.
- Frontend session-state integration.

Email verification is currently disabled. Do not introduce it without an approved scope change.

### M3 - Document Uploads & Storage

**Objective:** Allow authenticated users to upload supported documents and store them securely.

Delivered scope:
- Single-file streaming HTTP multipart uploads.
- Maximum upload size of 25 MB.
- Strict file-size enforcement.
- File extension, MIME type, signature, structure, and integrity validation.
- MinIO object-storage integration.
- PostgreSQL document metadata and upload-state persistence.
- Server-generated opaque storage keys.
- Per-user authorization and isolation.
- Upload failure handling and cleanup.

**Outcome:** Validated documents can be uploaded and stored privately, independently of subsequent processing.

Document lifecycle state follows the approved `upload_status`, `processing_status` and `deletion_status` separation in `docs/database-design-specification.md`.

### M4 - Document Text Extraction

**Objective:** Extract usable text from stored documents.

Supported formats:
- PDF

Other document formats are not accepted at the upload boundary in Phase 1.

Every accepted upload is queued for processing.

Delivered scope:
- Format-specific extraction implementations.
- Background extraction jobs.
- Extraction timeouts and resource limits.
- Extracted-text persistence.
- Extraction status and error handling.
- Source references for traceability.

**Outcome:** Supported documents can be processed asynchronously into usable, traceable text.

### M5 - AI Summarization

**Objective:** Generate useful summaries from extracted document content.

Supported formats:
- PDF (uses M4 extraction output)

Completed work:
- Hierarchical summarization: single-pass when content fits the model input budget; otherwise divide ordered chunks into sections, summarize each section, combine section summaries into a final structured summary.
- OpenRouter integration through a backend provider interface.
- Configurable AI model, request timeouts, and token budgets.
- Structured summary output with a defined JSON schema:
  - Document overview.
  - Key points.
  - Important findings.
  - Conclusions.
  - Notable details.
- Application-level validation and normalization of AI output.
- Token usage and provider metadata capture.
- Bounded retries with backoff for transient failures (rate limits, temporary outages, network timeouts), distinguishing retryable from permanent failures (invalid credentials, unsupported models, invalid configuration).
- Dedicated `document_summaries` table for final validated summaries (separate from `documents` and `document_contents`).
- `summarization_runs` and `section_summaries` tables to persist intermediate work per processing job, enabling resume on retry.
- Resume semantics: one summarization run per processing job; retries reuse the contiguous completed section prefix from the same run; a content fingerprint guards against reusing sections for different extracted content.
- Failed regeneration never overwrites an existing successful summary.
- Safe handling of untrusted document content in prompts.
- Job lease and lifecycle invariants respected; retries do not create duplicate or partially completed summaries.
- Successfully extracted content remains available after summarization failures.
- Five-document retention enforcement in the completion transaction, marking excess completed documents for deletion and recording cleanup jobs.

**Outcome:** Extracted document content can be converted into structured summaries asynchronously, with reliable retry and resume behavior.

### M6 - Frontend Document Experience

**Objective:** Provide users with a complete responsive interface for document ingestion, library management, processing visibility, and summaries.

Status: Completed.

Expected scope:
- Dashboard overview of the user's documents and processing information.
- Document upload interface with upload progress and validation feedback.
- Document library listing filename, format, size, upload date, and lifecycle statuses.
- Document details showing metadata, separate upload and processing states, safe failure information, structured summary preview, and `.txt` summary download.
- Processing stages represented from backend lifecycle state as Uploading, Extracting, Summarizing, Completed, and Failed without synthetic percentages.
- Authenticated Server-Sent Events (SSE) progress updates with reconnect reconciliation.
- Bounded polling and document-state retrieval fallback when SSE is unavailable.
- Responsive desktop and mobile layouts with accessible loading, empty, success, and failure states.

**Expected outcome:** Users can interact with the complete ingestion and summarization workflow through the Angular application.

## 4. Upcoming Milestones

### M7 - Processing Lifecycle & Reliability

**Objective:** Ensure the ingestion pipeline handles failures, retries, and worker restarts safely.

Expected scope:
- Clear separation of upload and processing states.
- Safe background-job claiming and execution.
- Worker restart and incomplete-job recovery.
- Idempotent processing where required.
- Bounded retries for transient failures.
- Storage and database consistency checks.
- Cross-user isolation tests.
- Document deletion and storage cleanup execution for cleanup jobs created by retention enforcement.
- Owner-scoped document deletion request lifecycle, including safe status codes, cleanup job creation, and pending deletion semantics.
- Frontend delete control on the document details page, including confirmation, pending deletion state, and library reconciliation.

Five-document retention selection and cleanup-job creation are delivered in M5; M7 covers cleanup execution.

**Expected outcome:** Processing failures do not corrupt successfully uploaded documents, create duplicate results, or leave the system permanently stuck.

### M8 - Phase 1 Completion & Production Readiness

**Objective:** Verify the complete application and prepare it for its first production deployment.

Expected scope:
- Automated unit test coverage and verification.
- Security and authorization verification.
- Performance and resource-usage verification.
- Production Amazon S3 adapter.
- Deployment configuration.
- Environment and secret management.
- Database migration and backup strategy.
- Structured logging and operational health checks.
- Deployment and operational documentation.
- Production hosting and deployment topology decision.

**Expected outcome:** A verified, deployable Phase 1 application.

## 5. Cross-Milestone Architectural Principles

All milestones must preserve these principles from PRD v1.0:

1. **Proportional complexity:** Introduce infrastructure only when the workload justifies it.
2. **PostgreSQL as application truth:** PostgreSQL owns metadata, upload state, and processing state.
3. **Object storage for file bytes:** MinIO is used locally and Amazon S3 in production, behind a narrow storage interface.
4. **Independent upload and processing lifecycles:** Successful upload must not depend on successful extraction or summarization.
5. **Asynchronous processing:** Extraction and AI requests must not block upload HTTP requests.
6. **Security throughout the pipeline:** Authenticate and authorize every operation, validate untrusted inputs, and isolate user workspaces.
7. **Bounded resource consumption:** Apply appropriate limits to uploads, extraction, background jobs, and AI requests.
8. **Narrow architectural interfaces:** Keep storage, extraction, job coordination, and AI providers replaceable behind clean interfaces.

## 6. Explicit Phase 1 Boundaries

The following capabilities are deferred and must not be introduced prematurely:

- Resumable uploads using tus.
- Direct S3 multipart uploads.
- Large-file upload strategies beyond the Phase 1 limit.
- Scanned PDF OCR.
- Image ingestion and processing.
- Audio ingestion and transcription.
- Video ingestion and FFmpeg processing.
- External message brokers.
- Premature microservices or distributed infrastructure.

These capabilities belong to later phases unless an explicitly approved requirement changes the scope.

## 7. Phase 1 Exit Criteria

Phase 1 is complete when:

1. Users can register and authenticate.
2. Users can upload PDF documents up to 25 MB.
3. Invalid, unsupported, and oversized files are rejected safely.
4. Validated files are stored privately.
5. Documents are processed asynchronously.
6. Extracted PDF content produces useful AI-generated summaries.
7. Users can view and download summaries.
8. Processing progress and failures are communicated accurately.
9. Cross-user document and processing access is prevented.
10. Worker restarts and processing failures are handled safely.
11. The application passes its required automated unit tests and security verification.
12. Production deployment requirements are documented and verified.

## 8. Milestone Execution Guidance

- Treat PRD v1.0 (`PRD.md`) as the authoritative product baseline.
- Follow `docs/database-design-specification.md` (v1.0) for schema, migrations and document lifecycle rules.
- Before implementing a milestone, inspect the existing repository and identify what is already implemented.
- Plan the milestone as appropriately scoped GitHub issues using the repository's issue template.
- Identify dependencies and unresolved decisions before implementation.
- Obtain project-owner approval of the milestone plan.
- Implement issues sequentially, delegating to the appropriate specialist agent.
- Require independent review before considering implementation complete.
- Address review findings and verify acceptance criteria.
- Commit completed work only after it passes review.
- Do not silently expand scope or change approved architectural decisions.
- Record significant decisions and update documentation when necessary.

This roadmap describes the intended Phase 1 sequence. Individual milestone plans may refine issue boundaries and implementation order, provided they preserve the approved PRD requirements and dependencies.

---

**Phase 1 target:** A secure, reliable, end-to-end document-ingestion and AI-summarization application, built on an architecture that can grow into a larger file-ingestion platform.
