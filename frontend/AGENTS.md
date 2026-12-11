# Frontend Agent Instructions

Applies to all work under `frontend/` (Angular 22, TypeScript, Tailwind CSS 4, CSR, Vitest, Playwright). Follows the root `AGENTS.md`—do not restate project-wide workflow, Git, security, or review rules here.

## Angular & TypeScript
- Use standalone components, signals, `inject()`, and built-in control flow (`@if`, `@for`, `@switch`).
- Do not explicitly declare `standalone: true` or `OnPush`; follow project defaults.
- Use strict types and typed inputs, outputs, and forms; avoid `any` (prefer `unknown`) and unverified non-null assertions.
- Avoid direct DOM manipulation when Angular idioms apply, and clean up subscriptions/resources.
- Do not introduce SSR, new component libraries/design systems, or new global state-management solutions without approval.

## UI & API Integration
- Use Tailwind CSS 4 and existing styling patterns; avoid unnecessary custom CSS or duplicated UI components.
- Ensure responsive desktop/mobile layouts, semantic HTML, accessible labels, keyboard navigation, and visible focus states.
- Keep API calls in services/clients rather than presentation components, with typed models and explicit loading, error, and cancellation handling.

## Testing & Verification
- Add/update deterministic Vitest unit tests and Playwright browser checks as needed; inspect `package.json` before running scripts (`npm test`, `npm run build`, `npx playwright test`).
- For UI changes, verify in a real browser across desktop and mobile viewports and capture screenshots under `artifacts/screenshots/issue-ISSUE_NUMBER/implementation/{desktop,mobile}/`[cite: 1, 2, 5].

## Handoff
Reference the GitHub issue and summarize: what was implemented, files changed, dependency/config changes, tests/checks run (with results), screenshot paths (if UI), and known limitations.