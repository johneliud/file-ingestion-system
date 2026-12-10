
# AGENTS.md

## 1. Project Overview

`file-ingestion-system` is a multi-user document ingestion and summarization application.

The system allows authenticated users to upload supported documents, have their contents extracted and processed, and receive AI-generated summaries.

The repository contains:

- `backend/` — Go API and background worker.
- `frontend/` — Angular application.
- `.opencode/` — OpenCode agent definitions and project-specific configuration.
- `.github/` — GitHub workflows and repository configuration.

Read the relevant directory-level `AGENTS.md` before working in `backend/` or `frontend/`.

## 2. Project Principles

Prioritize correctness, security, maintainability, and clear architecture over implementation speed.

- Understand existing code before changing it.
- Reuse established libraries and framework capabilities where appropriate.
- Avoid unnecessary dependencies and custom implementations of problems already solved by mature libraries.
- Prefer small, focused changes over broad refactoring.
- Do not introduce abstractions without a concrete need.
- Follow existing naming, formatting, and architectural conventions.
- Do not silently change approved product or architectural decisions.
- Do not implement functionality outside the assigned issue.

When requirements are unclear or conflict with existing decisions, explain the conflict and request clarification before proceeding.

## 3. Technology and Architecture

### Backend

- Go.
- PostgreSQL.
- MinIO for local object storage and S3-compatible storage in production.
- Server-Sent Events (SSE) for server-to-client progress updates.
- Resource-oriented HTTP endpoints.
- Header-based API versioning.

The backend has separate API and worker entrypoints. Consult `backend/AGENTS.md` for their exact paths and backend-specific conventions.

### Frontend

- Angular 22.
- TypeScript.
- Tailwind CSS.
- Client-side rendering (CSR).
- Standalone Angular components, signals, and dependency injection through `inject()`.

Consult `frontend/AGENTS.md` for frontend-specific conventions.

### API conventions

- Use resource-oriented endpoint names.
- Apply the project's established API version header.
- Do not introduce URL-based version prefixes such as `/api/v1`.
- Keep health endpoints unversioned.
- Use SSE for real-time processing updates. Do not introduce polling.

## 4. Product Scope and Approved Decisions

The project is developed through milestones.

The approved product requirements, architecture decisions, and milestone specifications are the source of truth for implementation.

Before starting an issue:

1. Read the issue and its acceptance criteria.
2. Read the relevant project specifications and architecture decisions.
3. Inspect the existing implementation.
4. Identify dependencies and affected components.
5. Confirm that the proposed implementation stays within the issue's scope.

Do not assume that a previously discussed idea is approved merely because it appears in conversation history.

Do not independently expand milestone scope, introduce new product requirements, or change approved architecture.

If an implementation requires a decision outside the approved scope, stop and request project-owner direction.

## 5. Milestone and GitHub Issue Management

The project owner approves the overall milestone plan before implementation begins.

After that approval, the orchestrator may manage the approved milestone's GitHub issues without requesting separate approval for every routine issue-management operation.

This includes:

- Creating and updating issues.
- Creating and applying relevant labels.
- Assigning issues to the appropriate implementation agent.
- Maintaining issue descriptions and acceptance criteria.
- Tracking dependencies and implementation progress.
- Closing issues after implementation and independent review are complete.

Issues must be:

- Small enough to implement and review independently.
- Clearly scoped.
- Written with actionable acceptance criteria.
- Assigned to the appropriate area of the application.
- Free from unrelated refactoring or speculative requirements.

Do not create duplicate issues. Inspect existing issues before creating new ones.

The orchestrator must not begin implementation until the milestone plan and its scope have been approved.

## 6. Agent Responsibilities

Use the specialized agents defined in `.opencode/agents/`.

### Orchestrator

The orchestrator coordinates milestone execution.

It is responsible for:

- Understanding the approved milestone.
- Breaking work into focused GitHub issues.
- Delegating implementation to the appropriate agent.
- Maintaining sequential execution.
- Tracking dependencies and progress.
- Coordinating independent review.
- Reporting decisions, blockers, and completion status.

The orchestrator should not implement backend or frontend features itself when a specialized agent is responsible for that work.

### Backend agent

Responsible for backend implementation within the assigned issue.

Must follow `backend/AGENTS.md`.

### Frontend agent

Responsible for frontend implementation within the assigned issue.

Must follow `frontend/AGENTS.md`.

### Reviewer

Responsible for independently assessing completed work.

The reviewer must not be the implementation agent reviewing its own changes.

The reviewer should inspect the implementation, run relevant checks, and report findings objectively.

## 7. Agent Collaboration

Work must proceed sequentially.

- Do not delegate independent implementation tasks to multiple agents in parallel.
- Complete and review one issue before moving to the next dependent issue.
- Give agents the relevant issue, specifications, and file references instead of repeating large amounts of project context in prompts.
- Keep delegation instructions short and specific.
- Do not ask an agent to modify files outside its responsibility without explicit authorization.
- The orchestrator must not silently rewrite or override an implementation agent's work.
- The reviewer must remain independent of implementation decisions.

The project owner retains final authority over scope, architecture, approvals, and release decisions.

## 8. Code Quality and Testing

All changes must be suitable for production use.

### General requirements

- Handle errors explicitly.
- Validate untrusted input.
- Avoid leaking secrets or sensitive information.
- Avoid unnecessary logging of personal data.
- Keep functions and components focused.
- Remove dead code introduced by the change.
- Update relevant documentation when behavior or setup changes.
- Do not weaken existing security controls to make tests pass.

### Testing

- Add or update tests for changed behavior.
- Include relevant success, failure, and boundary cases.
- Prefer meaningful assertions over tests that merely execute code.
- Do not mock the behavior that the test is intended to verify.
- Run the relevant checks before requesting review.
- Report checks that could not be run and explain why.

Do not claim that tests passed unless they were actually executed and passed.

## 9. Frontend Quality and Browser Verification

Frontend work must be evaluated in the running application, not solely through source-code inspection.

For UI issues:

- Verify the relevant user flows in the browser.
- Inspect desktop and mobile layouts.
- Check loading, empty, success, and error states where applicable.
- Check keyboard accessibility and semantic HTML.
- Look for layout overflow, clipping, inconsistent spacing, and broken interactions.
- Capture screenshots that demonstrate the implemented behavior.

### Screenshot location

Store review evidence under:

`artifacts/screenshots/issue-ISSUE_NUMBER/`

Use separate directories for implementation and review evidence, and organize screenshots by viewport where appropriate:

- `implementation/desktop/`
- `implementation/mobile/`
- `review/desktop/`
- `review/mobile/`

Screenshots are review artifacts, not application source files.

Do not commit screenshots unless the project owner explicitly requests it.

The reviewer should identify the viewport, application state, and relevant screenshot paths in the review report.

Do not claim mobile browser coverage unless the mobile viewport was actually tested.

## 10. Security and Privacy

Security is a core requirement, not an optional quality improvement.

- Treat uploaded files and their contents as untrusted.
- Enforce authentication and authorization on protected resources.
- Ensure users cannot access another user's documents, summaries, or processing data.
- Validate uploaded file types, sizes, signatures, and structure.
- Protect session credentials and secrets.
- Use parameterized database queries.
- Avoid exposing internal errors, credentials, or sensitive implementation details.
- Apply resource limits to document extraction and processing.
- Do not send private document content to external services except through the approved processing flow and required user disclosure.

Any suspected security vulnerability must be reported clearly. Do not silently work around it.


## 11. Git and Change Management

The project owner retains control over commits, pushes, merges, and releases.

### Branches

- Follow the project's established milestone and issue branch naming conventions.
- The orchestrator may create and switch feature branches after milestone approval.
- Never switch branches with uncommitted work unless explicitly authorized.
- Do not delete branches without explicit authorization.

### Changes

- Keep diffs focused on the assigned issue.
- Do not modify unrelated files.
- Do not discard, overwrite, or reset existing user changes.
- Do not amend existing commits unless explicitly authorized.
- Do not perform destructive Git operations without explicit authorization.

### Commits

- Obtain project-owner approval before committing.
- Verify the configured Git author identity before committing.
- Create one commit per changed file when the approved workflow requires it.
- Do not add `Co-authored-by` or other attribution trailers.

#### Commit message format

Use exactly:

`<type>: <description>`

Allowed types:

`feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, `revert`.

Rules:

- Write descriptions in the imperative mood.
- Apply the test: "If applied, this commit will ___".
- Keep the title concise and meaningful on its own.
- Base the message strictly on the actual diff.
- Default to the title alone. Add a bullet-point body only when requested by the project owner or when multiple distinct changes genuinely require explanation.
- Do not invent commit types.
- Do not use scopes or additional prefixes.

For initial project scaffolding, use `chore` or `feat`, never `initialize`.

Examples:

- Correct: `chore: add project scaffold and dependencies.`
- Correct: `feat: implement user registration.`
- Correct: `fix: prevent duplicate document processing.`
- Incorrect: `chore: project scaffold and dependencies`
- Incorrect: `initialize: add project scaffold`
- Incorrect: `feat(auth): implement user registration`

### Pushes, merges, and releases

- Obtain separate project-owner approval before pushing.
- Do not merge pull requests or release changes without authorization.

## 12. Independent Review and Completion

Implementation is not complete merely because code has been written.

The implementation agent must provide a concise handoff containing:

- What changed.
- Which files changed.
- Tests and checks executed.
- Test results.
- Known limitations or unresolved concerns.

The reviewer must independently:

1. Inspect the diff.
2. Evaluate the implementation against the issue's acceptance criteria.
3. Review relevant security and error-handling behavior.
4. Run appropriate tests and checks.
5. Verify browser behavior for UI changes.
6. Capture and report relevant screenshots.
7. Report findings with severity and file references.

The implementation agent must address valid review findings before the issue is considered complete.

The orchestrator must not mark an issue complete until the required implementation checks and independent review have passed.

## 13. Documentation

Keep documentation accurate and consistent with the implementation.

- Update documentation when an approved change affects setup, configuration, API behavior, architecture, or development workflows.
- Do not create redundant documentation.
- Do not document hypothetical or unimplemented behavior as though it exists.
- Prefer updating the existing authoritative document over creating another document covering the same subject.

## 14. Communication and Reporting

Keep agent communication concise, factual, and actionable.

When reporting progress:

- State what was completed.
- Identify relevant files and issues.
- Report actual test results.
- Identify blockers and decisions needed.
- Distinguish verified facts from assumptions.

Do not hide failed checks, incomplete work, or review findings.

Do not claim completion while required work remains outstanding.

## 15. Priority of Instructions

When instructions conflict, apply this order:

1. Explicit project-owner decisions and approvals.
2. Approved product requirements and architecture specifications.
3. This root `AGENTS.md`.
4. Relevant directory-level `AGENTS.md`.
5. Specialized agent instructions.
6. Existing implementation conventions.

Directory-level instructions may add more specific requirements for their respective areas, but must not silently override approved project-wide decisions.

When a conflict cannot be resolved using this hierarchy, stop and ask the project owner.
