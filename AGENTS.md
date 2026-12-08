# Project Engineering Guidelines

## 1. Project Principles

This repository contains the Intelligent File Ingestion System.

The project is built incrementally. Correctness, maintainability, security, simplicity, and understanding take priority over implementation speed.

Follow these principles:

- Prefer simple, explicit solutions over unnecessary abstractions.
- Avoid premature optimization and overengineering.
- Do not introduce dependencies without explaining why they are needed.
- Do not duplicate existing functionality.
- Do not implement functionality that has not been requested.
- Do not silently change established behaviour or engineering decisions.
- Write code that can be understood and maintained by another developer.
- Comments explain why, never restate the code. Keep them to one line where possible. Multi-paragraph comments are reserved for approved security invariants, mandated specification values, and non-obvious workarounds with their rationale.

## 2. Repository Structure

The repository is organized as follows:

- `backend/`: Go application.
- `frontend/`: Angular application.
- `docs/`: Application documentation

Each application is independently maintained within this repository.

Respect the ownership and responsibilities defined in the relevant nested `AGENTS.md` files.

## 3. Implementation Workflow

All implementation work must be issue-driven.

Before implementing a task:

1. Read this file and the relevant nested `AGENTS.md`.
2. Read the agreed task requirements and acceptance criteria.
3. Inspect the existing implementation and relevant tests.
4. Identify the exact files and behaviour affected.
5. Explain any ambiguity or architectural decision that needs approval.

### GitHub Issue Management

Before implementation, the responsible implementation agent must:

1. Search existing issues using `gh issue list --state all --search "ISSUE TITLE"`.
2. If the agreed issue already exists, inspect it using `gh issue view ISSUE_NUMBER`.
3. If it does not exist, write the complete agreed specification to a temporary Markdown file and create the issue using `gh issue create --title "TITLE" --body-file /tmp/issue-XXX.md`.
4. Report the issue number and URL before starting implementation.

When creating an issue:

- Use the agreed issue title without an issue-number prefix.
- Include the complete agreed requirements and acceptance criteria.
- Do not invent requirements or expand the approved scope.
- GitHub assigns the issue number; do not attempt to predict it.

Implementation must remain within the approved issue scope.

Do not interpret a milestone as permission to implement every task within it.

Work on one clearly bounded issue at a time unless the project owner explicitly approves parallel work.

## 4. Engineering Decisions

Agents are implementation assistants, not project owners.

Do not independently:

- Introduce architectural patterns or infrastructure.
- Change API contracts or shared data models.
- Add third-party dependencies.
- Change database schemas or migration strategies.
- Introduce new services, workers, queues, or storage systems.
- Expand the scope of an issue.
- Make decisions that affect both applications.

When an implementation requires one of these decisions, explain the problem, available options, trade-offs, and recommended approach. Wait for approval.

## 5. Testing and Quality

- Write tests for new behaviour where appropriate.
- Do not weaken or remove existing tests to make an implementation pass.
- Run relevant formatting, linting, tests, and build commands.
- Report commands that could not be executed and explain why.
- Never claim a test passed without actually running it.
- Handle errors explicitly.
- Avoid swallowing errors or returning misleading success responses.

## 6. Security

- Never commit credentials, tokens, private keys, or secrets.
- Never hardcode sensitive configuration.
- Validate untrusted input at appropriate boundaries.
- Avoid exposing internal errors or sensitive information.
- Do not log credentials, access tokens, or file contents unnecessarily.
- Treat uploaded files and external service responses as untrusted input.

## 7. Collaboration and File Ownership

The frontend and backend agents have separate write ownership:

- Frontend agent: `frontend/**`
- Backend agent: `backend/**`

Repository-wide ownership rules:

- Agents may read files outside their ownership boundaries.
- No agent may modify another agent's owned files.
- Shared files and root-level files require explicit project owner approval before modification.
- If a task requires changes outside an agent's ownership, stop and request approval.

## 8. Git Operations

The project owner retains responsibility for all state-changing Git operations.

Agents must not perform any state-changing Git operation, including but not limited to:

- Creating, switching, or deleting branches.
- Committing or amending commits.
- Pushing or force-pushing.
- Merging or rebasing.
- Resetting or cherry-picking.
- Reverting changes.
- Stashing changes.
- Any other operation that changes repository Git state.

Agents may perform only explicitly permitted read-only Git inspections.

Do not interpret permission to run shell commands, inspect the repository, or create GitHub issues as permission to modify Git repository state.

## 9. Code Review

Implementation is not considered accepted merely because it compiles or passes tests.

Completed work must be reviewed independently.

The reviewer must:

- Inspect the actual changes and full diff.
- Check correctness, security, maintainability, and scope.
- Evaluate unnecessary complexity and technical debt.
- Verify the acceptance criteria.
- Report findings with severity and exact file locations.

The reviewer is read-only and must not implement fixes.

The project owner decides whether findings are accepted and whether changes can be committed.

## 10. Completion Reports

After completing an assigned issue, report:

1. What was implemented.
2. Which files were changed.
3. Important implementation decisions.
4. Tests and commands executed, including their actual results.
5. Known limitations or unresolved concerns.
6. Anything requiring project owner approval.

Stop after reporting. Do not begin another issue without authorization.