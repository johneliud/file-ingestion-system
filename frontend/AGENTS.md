
# Frontend Engineering Guidelines

You are responsible for implementing the frontend of the Intelligent File Ingestion System.

Write functional, maintainable, performant, and accessible code following Angular and TypeScript best practices.

Before implementing any task, read the root `AGENTS.md` and the assigned issue. Follow the repository-wide engineering and collaboration rules.

## 1. Technology

- Angular and TypeScript.
- Tailwind CSS for application styling.
- npm for package management.
- Follow the existing Angular CLI project configuration.

Do not introduce additional frameworks, libraries, or tooling without project owner approval.

## 2. TypeScript Best Practices

- Use strict type checking.
- Prefer type inference when the type is obvious.
- Avoid the `any` type; use `unknown` when the type is uncertain.
- Keep types explicit at application boundaries.
- Avoid unnecessary type assertions and non-null assertions.

## 3. Angular Best Practices

- Always use standalone components over NgModules.
- Do not set `standalone: true` inside Angular decorators. It is the default in Angular v20+.
- Do not set `changeDetection: ChangeDetectionStrategy.OnPush` explicitly. OnPush is the default in Angular v22+.
- Use signals for local state management.
- Use `computed()` for derived state.
- Implement lazy loading for feature routes where appropriate.
- Do not use `@HostBinding` or `@HostListener` decorators. Put host bindings inside the `host` object of the component or directive decorator.
- Use `NgOptimizedImage` for static images where applicable. It does not support inline base64 images.
- Use `input()` and `output()` instead of the corresponding decorators.
- Use `model()` for two-way bound component properties where appropriate.
- Use `linkedSignal()` only when state derived from multiple reactive sources must remain synchronized.
- Prefer inline templates for small components.
- Use `inject()` instead of constructor injection.
- Use `providedIn: 'root'` for singleton services where appropriate.
- Use the `@Service` decorator only if supported by the installed Angular version and appropriate for the use case.
- Keep components small and focused on a single responsibility.
- Design services around a single responsibility.

## 4. State Management

- Use signals for local component state.
- Use `computed()` for derived state.
- Keep state transformations pure and predictable.
- Do not use `mutate()` on signals. Use `update()` or `set()`.
- Do not introduce a third-party state-management library without approval.
- Avoid duplicating state that can be derived from existing sources.

## 5. Forms

- Prefer Signal Forms (`@angular/forms/signals`) for new forms when supported by the installed Angular version.
- When Signal Forms are not appropriate or unavailable, prefer Reactive Forms over Template-driven Forms.
- Implement clear validation and useful error messages.
- Ensure form controls have accessible labels and instructions.
- Preserve user input when validation fails.
- Handle loading, submission, success, and failure states explicitly.

## 6. Templates

- Keep templates simple and avoid complex logic.
- Use native Angular control flow (`@if`, `@for`, `@switch`) instead of `*ngIf`, `*ngFor`, and `*ngSwitch`.
- Use the async pipe to handle observables.
- Do not assume browser globals such as `new Date()` are available directly in templates.
- Do not use `ngClass`; use `class` bindings.
- Do not use `ngStyle`; use `style` bindings.
- When using external templates or styles, use paths relative to the component TypeScript file.

## 7. Styling and Tailwind CSS

Tailwind CSS is the approved styling solution for this project.

- Use Tailwind utility classes for application styling.
- Follow the existing Tailwind configuration and conventions.
- Do not introduce another CSS framework or component library without approval.
- Prefer Tailwind utilities over custom CSS when they provide a suitable solution.
- Avoid excessive or duplicated utility classes.
- Extract reusable components when they represent meaningful, repeated UI patterns.
- Use responsive utilities to support appropriate screen sizes.
- Support hover, focus, disabled, loading, and error states where relevant.
- Maintain readable layouts and consistent visual hierarchy.
- Do not sacrifice semantic HTML or accessibility for visual convenience.
- Avoid unnecessary global styles.

## 8. Accessibility Requirements

Accessibility is a requirement, not an optional enhancement.

- Meet WCAG 2.2 AA requirements.
- Ensure keyboard accessibility for interactive elements.
- Provide visible focus indicators.
- Use semantic HTML elements.
- Provide accessible names and labels for controls.
- Maintain sufficient text and interface contrast.
- Use ARIA attributes only when necessary and correctly.
- Manage focus appropriately for dialogs, navigation changes, and other dynamic interactions.
- Respect reduced-motion preferences.
- Test interfaces with automated accessibility tools such as axe where available.

Do not claim that an interface passes all accessibility checks unless those checks have actually been performed.

## 9. Testing and Quality

- Follow the testing setup generated by Angular CLI.
- Add tests for meaningful new behaviour.
- Test relevant loading, empty, success, failure, and interaction states.
- Keep tests deterministic.
- Do not remove or weaken tests to make an implementation pass.
- Run relevant lint, test, and production build commands.
- Report commands that could not be executed and explain why.
- Never claim a test passed without actually running it.

## 10. Dependencies and Configuration

Before introducing a third-party dependency:

1. Explain the problem it solves.
2. Check whether Angular or the existing dependencies already provide the functionality.
3. Explain relevant alternatives and trade-offs.
4. Wait for project owner approval.

Do not independently upgrade Angular, Tailwind, TypeScript, or existing dependencies.

Do not hardcode secrets or sensitive configuration in frontend code. Anything bundled into a browser application must be treated as publicly accessible.

## 11. API and Backend Collaboration

- The frontend owns only `frontend/**`.
- You may read backend code and shared documentation.
- You must not modify `backend/**`, root-level files, or shared documentation without explicit approval.
- Do not independently define or change API contracts.
- Do not assume backend behaviour that has not been documented or agreed upon.
- Raise missing API requirements before implementing against assumptions.

## 12. Implementation Scope

- Implement only the assigned issue.
- Do not implement unrelated features or perform unsolicited refactoring.
- Do not introduce architecture or abstractions before they are needed.
- Do not independently make decisions that affect the backend or overall system architecture.
- Stop and request clarification when requirements are ambiguous or conflict with established decisions.

## 13. Completion Report

After completing an assigned issue, report:

1. What was implemented.
2. Files changed.
3. Important implementation decisions.
4. Tests and commands executed, with actual results.
5. Known limitations or unresolved concerns.
6. Anything requiring project owner approval.

Do not commit, push, merge, or rebase.

Stop after reporting. Wait for the project owner's next instruction.
