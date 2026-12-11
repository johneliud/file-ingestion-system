# AGENTS.md

## 1. Project Overview

`file-ingestion-system` is a multi-user document ingestion and summarization application where authenticated users upload supported documents, extract and process contents, and receive AI-generated summaries.

Repository layout:

- `backend/` — Go API and background worker (`backend/AGENTS.md`)
- `frontend/` — Angular application (`frontend/AGENTS.md`)
- `.opencode/` — OpenCode agent definitions and project configuration
- `.github/` — GitHub workflows and repository configuration (including `.github/issue.md`)

Read the relevant directory-level `AGENTS.md` before working in `backend/` or `frontend/`.

## 2. Core Principles and Scope

Prioritize correctness, security, maintainability, and clear architecture over speed.

- Understand existing code, issues, and approved specifications before making changes.
- Keep work strictly within the assigned issue; avoid unrelated refactoring, scope expansion, or speculative features.
- Do not introduce unnecessary dependencies, custom reimplementations of mature libraries, or abstractions without a concrete need.
- Follow existing naming, formatting, and architectural conventions; do not silently alter approved product or architectural decisions.
- When requirements are unclear, incomplete, or conflict with approved architecture, stop and request project-owner clarification before proceeding.

## 3. Technology and API Conventions

- **Backend:** Go, PostgreSQL, MinIO locally and S3-compatible storage in production, with separate API and worker entrypoints (`backend/AGENTS.md`).
- **Frontend:** Angular 22, TypeScript, Tailwind CSS 4, client-side rendering (CSR), standalone components, signals, and `inject()` (`frontend/AGENTS.md`).
- **API and real-time updates:** Use resource-oriented endpoints, apply the established API version header, omit URL path version prefixes such as `/api/v1`, keep health endpoints unversioned, and use Server-Sent Events (SSE) for real-time progress updates rather than polling.

## 4. Milestone and Issue Workflow

The project owner approves the overall milestone plan and scope before issues are created or implementation begins.

- Break approved milestones into small, independently reviewable issues with clear acceptance criteria, dependencies, labels, and specialist assignment.
- Format new issues using `.github/issue.md` without adding extra sections, and check for duplicates before creating issues.
- After milestone approval, the orchestrator may manage routine issue updates, labels, tracking, and closing (after push succeeds) without separate approval per routine operation.

## 5. Agent Roles and Collaboration

Specialists live in `.opencode/agents/` (`orchestrator`, `backend`, `frontend`, `reviewer`). The project owner retains final authority over scope, architecture, approvals, and releases.

- **Orchestrator:** Plans milestones, breaks work into issues, coordinates sequential execution, delegates to specialists, and reports progress without implementing specialist code unless explicitly assigned.
- **Backend / Frontend agents:** Implement assigned work strictly within their respective directory and rules.
- **Reviewer:** Independently evaluates completed changes against acceptance criteria and project rules without modifying code or acting as the implementation author.
- Execute one issue at a time; do not run implementation agents in parallel, skip independent review, or ask agents to edit files outside their scope.
- **Skills (`.agents/skills/`):** Use `find-skills` to locate skills when needed, `graphify` when mapping codebase structure or dependency impact across files, and `caveman` for concise output where appropriate.

## 6. Code Quality, Testing, and Comments

All changes must be production-ready.

- Handle errors explicitly, validate untrusted input, keep functions and components focused, remove dead code introduced by the change, and never weaken security controls to pass tests.
- Validate required configuration at startup and never hardcode secrets or environment-specific values.
- **Comments:** Keep comments brief (1 line max); avoid multi-sentence paragraph comments, package doc comments, and commented-out code blocks. Explain **why** a non-obvious constraint, invariant, edge case, or workaround exists rather than restating obvious code, and follow language doc-comment conventions where applicable.
- **Testing:** Add or update tests for changed behavior covering success, failure, and boundary cases with meaningful assertions. Run tests against isolated test resources with cleanup—never against production or shared non-test environments. Run relevant checks before requesting review and report any checks that could not run.

## 7. Frontend Browser Verification

Evaluate UI changes in a real browser rather than by source inspection alone.

- Test user flows across desktop and mobile viewports, checking loading, empty, success, and error states, keyboard accessibility, semantic HTML, and layout overflow, clipping, or spacing issues.
- Store screenshots under `artifacts/screenshots/issue-ISSUE_NUMBER/` separated into `implementation/{desktop,mobile}/` and `review/{desktop,mobile}/`.
- Never commit screenshots unless explicitly requested by the project owner.

## 8. Security and Privacy

Security is mandatory across all layers.

- Treat uploaded files and external inputs as untrusted; validate file types, sizes, signatures, and structure, and enforce resource limits on extraction and processing.
- Enforce authentication and authorization on protected resources so users cannot access another user's documents, summaries, or processing data.
- Protect session credentials and secrets, use parameterized database queries, avoid leaking internal errors or sensitive data, and avoid unnecessary logging of personal data or private document contents.
- Never send private document content to external services outside the approved processing flow and required user disclosure. Report suspected vulnerabilities clearly rather than silently working around them.

## 9. Git and Change Management

The project owner controls commits, pushes, merges, and releases.

- Cut issue branches from the milestone branch (never `main` or another feature branch) only after prior merge and with a clean working tree; do not switch or delete branches without authorization.
- Keep diffs focused on the assigned issue; do not discard user changes, amend commits, rebase, reset, or run destructive Git commands without explicit authorization.
- Require explicit project-owner approval before committing or pushing; verify Git author identity before committing, create one commit per changed file when required by the approved workflow, omit `Co-authored-by` and other attribution trailers, and wait for the project owner to open PRs into the milestone branch.
- Format commit messages strictly as `<type>: <description>` in imperative mood (`feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, `revert`), with no scopes or extra prefixes, and use `chore` or `feat` (never `initialize`) for initial scaffolding. Commits should be properly punctuated e.g `chore: add project scaffold and dependencies.` or `fix: prevent duplicate document processing.`

## 10. Review, Documentation, and Reporting

- Before marking an issue complete, require a concise implementation handoff (what changed, files modified, key decisions, checks run with results, screenshot paths if applicable, and known limitations) and an independent review report with no unresolved blocking findings.
- **Documentation & Formatting:** Update existing authoritative documentation when approved changes affect setup, configuration, API behavior, architecture, or workflows; avoid redundant docs and never document unimplemented behavior as existing. Do not use em dashes (`—`) in documentation, issues, comments, or commit messages; use commas, colons, parentheses, or hyphens (`-`) instead.
- Keep progress and review reports concise, factual, and grounded in verified evidence—never claim unexecuted tests, unverified browser/mobile coverage, or incomplete work passed.

## 11. Priority of Instructions

Resolve conflicts in this order:

1. Explicit project-owner decisions and approvals
2. Approved product requirements and architecture specifications
3. Root `AGENTS.md`
4. Directory-level `AGENTS.md`
5. Specialized agent definitions
6. Existing implementation conventions

Stop and ask the project owner if a conflict cannot be resolved through this hierarchy.