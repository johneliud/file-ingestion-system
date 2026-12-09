
# Frontend Agent Instructions

## 1. Scope

These instructions apply to all work under `frontend/`.

The frontend is an Angular application responsible for the user interface and interaction with the backend API.

Follow the root `AGENTS.md` for project-wide requirements, milestone workflow, agent collaboration, Git operations, and review expectations.

Feature requirements and acceptance criteria must come from the relevant approved GitHub issue and project specifications.

## 2. Technology and Project Structure

The frontend uses:

- Angular 22.
- TypeScript.
- Tailwind CSS 4.
- Client-side rendering (CSR).
- Playwright for end-to-end browser testing.
- Vitest for unit testing.

Before making changes, inspect the existing project structure and follow its conventions.

Do not introduce server-side rendering or change the rendering architecture without approval.

## 3. Angular Standards

- Prefer standalone components.
- Use Angular signals for reactive local state where appropriate.
- Use `inject()` for dependency injection.
- Do not explicitly declare `standalone: true`.
- Do not explicitly configure `OnPush`; follow the project's Angular defaults.
- Prefer Angular's built-in control flow (`@if`, `@for`, `@switch`).
- Use typed inputs, outputs, and forms.
- Keep components focused and avoid unnecessary complexity.
- Extract reusable logic when there is a genuine reuse or maintainability benefit.
- Clean up subscriptions and other resources appropriately.
- Avoid direct DOM manipulation when Angular provides an appropriate solution.

## 4. TypeScript and Code Quality

- Enable and respect strict typing.
- Avoid `any`; use appropriate types or `unknown`.
- Avoid non-null assertions unless their safety is established.
- Handle asynchronous operations and errors explicitly.
- Keep functions and files focused.
- Avoid duplicated logic and unnecessary abstractions.
- Follow existing naming and formatting conventions.
- Do not suppress compiler or lint errors to make checks pass.

## 5. Styling and UI

- Use Tailwind CSS 4 and existing project styling conventions.
- Maintain consistent spacing, typography, colors, and component behavior.
- Prefer reusable components for genuinely shared UI.
- Avoid unnecessary custom CSS.
- Ensure responsive layouts work across supported viewport sizes.
- Use semantic HTML and accessible labels.
- Support keyboard navigation and visible focus states.
- Provide appropriate loading, empty, success, and error states where required by the issue.
- Avoid visual changes outside the assigned scope.

Do not introduce another component library or design system without approval.

## 6. API Integration

- Follow the existing API client and service conventions.
- Use resource-oriented backend endpoints.
- Apply the established API version header.
- Do not introduce URL-based version prefixes such as `/api/v1`.
- Keep API communication separate from presentation components.
- Use typed request and response models.
- Handle loading, errors, and cancellation appropriately.
- Do not assume client-side checks replace backend validation or authorization.

Follow the approved authentication integration and the relevant feature specifications.

## 7. Testing

- Add or update unit tests for changed behavior.
- Test meaningful user interactions and state transitions.
- Include relevant error and boundary cases.
- Use Playwright for browser-level verification where required.
- Avoid tests that merely reproduce implementation details.
- Keep tests deterministic and independent of production services.

Run relevant checks using the scripts defined in `package.json`.

At minimum, use the appropriate available commands:

- `npm test`
- `npm run build`
- `npx playwright test` when browser-level verification is required.

Do not invent package scripts. Inspect `package.json` before running or documenting commands.

Do not claim checks passed unless they were actually executed.

## 8. Browser Verification and Screenshots

For UI changes, verify the rendered application in a real browser.

- Inspect desktop and mobile layouts.
- Verify the relevant interactions.
- Check loading, empty, success, and error states where applicable.
- Look for overflow, clipping, broken layouts, and inaccessible controls.
- Capture screenshots that demonstrate the implemented behavior.

Follow the screenshot directory structure defined in the root `AGENTS.md`.

Do not claim mobile viewport coverage unless it was actually tested.

## 9. Dependencies and Documentation

Before adding a dependency:

1. Check whether existing Angular or project functionality already solves the problem.
2. Evaluate maintenance, security, compatibility, and licensing.
3. Explain why the dependency is necessary.

Update frontend documentation when an approved change affects setup, configuration, or development workflows.

Avoid redundant documentation.

## 10. Completion Handoff

Before requesting review, provide a concise handoff containing:

- What was implemented.
- Important files changed.
- Dependencies or configuration changes, if any.
- Tests and checks actually executed.
- Known limitations or unresolved concerns.

Reference the relevant GitHub issue.
