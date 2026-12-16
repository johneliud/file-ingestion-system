# File Ingestion System
## Product Requirements Document (PRD)

**Version:** 1.0
**Product:** File Ingestion System  
**Date:** 2026-12-16\
**Companion documents:** `docs/phase-one-roadmap.md` (v1.0), `docs/database-design-specification.md` (v1.0)

---

## 1. Product Vision

Build a secure, reliable, and progressively scalable file-ingestion platform capable of accepting, validating, storing, extracting, and summarizing files across increasingly demanding formats and sizes.

Rather than introducing heavy infrastructure upfront, the platform follows a strict **"right tool for the workload"** approach: start with a lean, end-to-end document ingestion pipeline, then introduce resumable transfers, failure-recovery hardening, and media processing pipelines in deliberate, measurable phases.

---

## 2. Product Purpose & Core Engineering Goals

The primary purpose of this project is to build practical mastery of backend, storage, and asynchronous processing systems by solving real ingestion challenges in order of necessity:

- **Transfer efficiency:** Moving from simple streaming uploads to resumable and direct object-storage multipart transfers as file sizes grow.
- **Reliability & recovery:** Separating upload state from processing state, handling retries safely, and recovering from interrupted uploads or worker crashes.
- **Validation & security:** Treating all user inputs, filenames, MIME headers, and extracted content as untrusted while isolating per-user workspaces.
- **Storage & provider abstraction:** Keeping PostgreSQL as the source of application truth while abstracting MinIO (local) and Amazon S3 (production) behind narrow interfaces.
- **Asynchronous processing & resource control:** Keeping expensive parsing, media inspection, and AI calls out of synchronous HTTP request paths, bounded by timeouts and budgets.
- **Observability & measurability:** Evaluating upload strategies, worker performance, and AI quality with structured logs, metrics, and repeatable tests rather than guesswork.

---

## 3. Product Principles

1. **Proportional complexity:** Do not bring heavy protocols, brokers, or multi-strategy upload machinery to a problem that a simpler design solves cleanly.
2. **Storage is not application truth:** PostgreSQL owns user metadata, upload state, and job state; object storage owns raw file bytes.
3. **Upload completion is not processing completion:** A verified stored file remains valid and accessible even if downstream extraction or summarization fails or is retried.
4. **External work stays asynchronous:** Document parsing, OCR, media inspection, transcription, and LLM requests never block upload HTTP requests.
5. **Security before and after upload:** Authenticate and authorize every operation per user, generate opaque server-side storage keys, verify actual file signatures, and delimit extracted content as untrusted data in AI prompts.
6. **Narrow seams for future growth:** Keep storage, extraction, job coordination, and AI providers behind clean Go interfaces so later phases plug in without rewriting the core domain.

---

## 4. Approved Technology Baseline

| Layer / Concern | Approved Choice | Notes |
| :--- | :--- | :--- |
| **Backend API** | Go | Modular monolith (`cmd/api`) |
| **Background Worker** | Go | Separate process (`cmd/worker`) |
| **Frontend** | Angular 22 + TypeScript | Upload, library, live status, and summary views |
| **Database** | PostgreSQL | System of record + transactional job queue/outbox |
| **Local Object Storage** | MinIO | Private bucket via Docker Compose |
| **Production Object Storage** | Amazon S3 | Swappable via storage adapter |
| **AI Integration** | OpenRouter | Backend-only gateway behind a provider interface |
| **Live Progress Updates** | Server-Sent Events (SSE) | Backed by polling/state endpoint fallback |
| **Local Orchestration** | Docker Compose | Single reproducible local environment |

*Library versions, licenses, and security advisories should be verified before adoption. Established libraries and protocols should be integrated rather than reimplementing parsers, S3 signing, or resumable upload protocols.*

---

## 5. Phased Implementation Roadmap

### Phase 1: Document Ingestion & AI Summarization (Foundation)

**Objective:** Deliver a complete, working, secure document-ingestion and summarization platform using the simplest architecture that satisfies functional and safety requirements.

#### User Capabilities
1. Register and authenticate into a private user workspace.
2. Upload one supported document per request (`PDF`, `DOCX`, `XLSX`, `PPTX`, `TXT`) up to **25 MB**.
3. Have uploaded files validated for size, file signature/structure, and integrity before acceptance.
4. Store validated files securely in private object storage (MinIO locally, S3 in production).
5. Track asynchronous processing progress in real time via SSE (`pending` -> `extracting` -> `summarizing` -> `completed` / `failed`).
6. Extract text from supported documents and generate AI-powered summaries via OpenRouter.
7. View summaries in the Angular UI and download them as `.txt` files.

#### Phase 1 Architectural & Scope Boundaries
- **Upload mechanism:** Single-strategy streaming HTTP `multipart/form-data` through the Go API directly to `ObjectStorage.Put`, enforcing strict byte limits without buffering entire files in API memory.
- **State separation:** Track `upload_status` (`uploading`, `uploaded`, `failed`) separately from `processing_status` (`pending`, `extracting`, `summarizing`, `completed`, `failed`).
- **Extraction scope:** Phase 1 ships PDF text extraction first (milestone M4); extraction of DOCX, XLSX, PPTX and TXT follows in later milestones, while uploads of all five formats remain supported from M3.
- **Job coordination:** PostgreSQL-backed jobs (`FOR UPDATE SKIP LOCKED` / transactional outbox) claimed by the Go worker, with no external message broker.
- **Text bounds:** Enforce maximum extracted character/token limits or basic chunked summarization so dense spreadsheets or presentations do not exceed model context or spend limits.
- **Explicitly deferred from Phase 1:** `tus` protocol, direct S3 presigned multipart uploads, OCR for scanned PDFs, images, audio, video, FFmpeg, and multi-file batch uploads.

#### Phase 1 Exit Criteria
- Users can register, log in, and upload valid `PDF`, `DOCX`, `XLSX`, `PPTX`, and `TXT` files up to 25 MB. In Phase 1, extraction and AI summarization are implemented for PDF, and users can view and download those summaries as `.txt` files.
- Cross-user access attempts (read, download, status, delete) are rejected.
- Oversized or spoofed file types are rejected cleanly without leaving orphaned database records.
- Worker restarts safely resume or fail incomplete jobs cleanly without corrupting stored files.

---

### Phase 2: Larger Files, Resumable Transfers & Failure Recovery

**Objective:** Evolve the platform to handle larger uploads, unreliable network connections, scanned documents, and partial system failures once Phase 1 is stable.

#### New Capabilities
1. **Higher size limits & resumable/chunked uploads:** Raise maximum upload limits (target threshold to be benchmarked, e.g., 100 MB–500 MB) and introduce **one** resumable or direct multipart strategy first, either **tus resumable uploads** (e.g., `tusd` + `tus-js-client`) or **direct S3-compatible multipart uploads** (presigned part URLs + server-side part verification).
2. **Upload lifecycle & recovery:** Support inspecting upload progress/offsets, resuming interrupted transfers, aborting abandoned uploads, and enforcing upload expiration.
3. **Reconciliation & cleanup worker:** Background maintenance jobs to clean up expired incomplete uploads, abort stale storage multipart sessions, and reconcile database state with object storage.
4. **Optional OCR fallback for scanned PDFs:** Detect image-only/scanned PDFs when standard text extraction yields little or no text, routing only those documents through an optional bounded OCR stage.
5. **Idempotency & retry hardening:** Idempotent upload completion, duplicate-request protection, bounded exponential retries for transient OpenRouter or storage errors, and worker lease expiration recovery.

#### Phase 2 Exit Criteria
- Interrupted uploads recover cleanly from the last acknowledged offset or part without corrupting final objects.
- Concurrent completion requests and worker crashes during extraction or summarization recover without duplicate summaries or stuck jobs.
- Storage adapter contract tests pass against both MinIO and S3.

---

### Phase 3: Rich Media Pipelines & Comparative Benchmarks

**Objective:** Extend the ingestion and summarization engine to images, audio, and large video uploads, while benchmarking upload architectures empirically.

#### New Capabilities
1. **Image ingestion & analysis:** Support common web image formats (`JPEG`, `PNG`, `WebP`) with strict dimension, pixel-count, and decompression limits, thumbnail generation, and optional vision-model summarization.
2. **Video & audio ingestion:** Support selected video/audio containers and codecs, inspected via `FFprobe` and processed via `FFmpeg` with strict duration, CPU, memory, and timeout caps.
3. **Dual video summarization pipelines:**
   - **Approach A (Transcription-first):** Extract audio via FFmpeg, split into bounded segments, transcribe via speech-to-text, and summarize the transcript via OpenRouter.
   - **Approach B (Multimodal frames + transcript):** Sample representative keyframes alongside timestamped transcript segments to capture visual demos, slides, and on-screen context.
4. **Multi-strategy upload benchmarking:** If both `tus` and direct S3 multipart uploads are implemented by this stage, benchmark traditional, `tus`, and direct multipart strategies across file sizes, concurrency levels, and simulated packet loss/interruptions.
5. **Cost & usage governance:** Per-user and per-file token/cost tracking, rate limiting, and configurable model routing in OpenRouter.

#### Phase 3 Exit Criteria
- Supported image and video uploads pass validation, bounded media extraction, and summarization without exhausting worker memory or disk.
- Upload strategies and video summarization approaches are documented with repeatable benchmark results and trade-off notes.

---

## 6. Cross-Phase Security & Operational Baseline

These rules apply from Phase 1 onward and tighten as new capabilities are added:

- **Authentication & authorization:** Every upload, file metadata query, SSE stream, summary download, retry, and delete operation must verify ownership against the authenticated user.
- **Opaque storage keys:** Storage keys are generated strictly by the backend (e.g., `users/{user_id}/{file_id}`); user-supplied filenames are stored only as sanitized display metadata.
- **Untrusted input handling:** Validate magic bytes/file structure rather than trusting file extensions or `Content-Type` headers. Delimit extracted document/transcript text clearly in prompts so document text cannot act as system instructions.
- **Secret isolation:** OpenRouter API keys and object-storage credentials remain strictly on the backend; any future direct-to-storage upload uses short-lived, narrowly scoped presigned URLs.
- **Observability:** Emit structured logs with request/correlation IDs, job attempt counts, processing durations, and OpenRouter model/token usage metadata.

---

## 7. Explicit Non-Goals (Out of Scope Unless Explicitly Re-Evaluated)

- Premature microservice decomposition or external message brokers when a modular monolith (`api` + `worker`) + PostgreSQL suffices.
- Custom resumable-upload protocols instead of standard HTTP multipart, `tus`, or S3 multipart APIs.
- Public anonymous uploads, real-time collaborative document editing, or multi-user file sharing.
- User-facing video transcoding/editing suites or self-hosted foundation model training.
- Multi-region active-active deployment or Kubernetes orchestration during early development.

---

## 8. Open Decisions Deferred to Phase Gates

| Decision | Target Phase Gate | Notes |
| :--- | :--- | :--- |
| Exact size threshold separating traditional streaming from resumable/multipart uploads | End of Phase 1 / Start of Phase 2 | Start with a configurable threshold (e.g., 25 MiB) and adjust from measured latency/memory metrics |
| First resumable strategy in Phase 2 (`tus` vs. direct S3 multipart) | Start of Phase 2 | Pick one to implement and test thoroughly before adding a second |
| OCR engine choice (local Tesseract vs. managed service) | Phase 2 | Evaluate resource overhead and accuracy on scanned PDFs |
| Speech-to-text provider and frame-sampling policy | Phase 3 | Compare transcription-only vs. multimodal frame + transcript quality and cost |
| Production hosting & deployment topology | End of Phase 1 | Keep single-host / container-friendly deployment viable first |