/** Identity shape returned by every backend authentication endpoint. */
export interface UserIdentity {
  readonly id: string;
  readonly email: string;
}

export type AuthStatus = 'unknown' | 'loading' | 'authenticated' | 'unauthenticated';

export type AuthErrorKind =
  | 'invalid-credentials'
  | 'duplicate-email'
  | 'validation'
  | 'session-expired'
  | 'contract'
  | 'server'
  | 'network';

/** User-facing failure; the message is what the UI may show, so it never carries internal detail. */
export interface AuthError {
  readonly kind: AuthErrorKind;
  readonly message: string;
}

/** Password policy mirrored from the backend; the server stays authoritative (docs/database-design-specification.md, section 4.1). */
export const PASSWORD_MIN_LENGTH = 15;
export const PASSWORD_MAX_LENGTH = 128;

/** Wording of every failure the application may show; it never carries internal detail. */
export const MESSAGES = {
  sessionExpired: 'Your session has expired. Please sign in again.',
  invalidCredentials: 'Incorrect email or password.',
  server: 'Something went wrong on our side. Please try again later.',
  network: 'Cannot reach the server. Check your connection and try again.',
  unreadableResponse: 'The server answered with a response the application cannot read.',
  invalidSubmission: 'The server would not accept those details.',
} as const;

/** Shown when a failure escapes the service's own error mapping. */
export const UNMAPPED_FAILURE: AuthError = {
  kind: 'contract',
  message: MESSAGES.invalidSubmission,
};

export function isAuthError(value: unknown): value is AuthError {
  if (typeof value !== 'object' || value === null) {
    return false;
  }
  const { kind, message } = value as Partial<AuthError>;
  return typeof kind === 'string' && typeof message === 'string';
}

/** Reads the identity from a response body, or null when the server answered something the application does not understand. */
export function parseIdentity(body: unknown): UserIdentity | null {
  if (typeof body !== 'object' || body === null) {
    return null;
  }
  const { id, email } = body as { id?: unknown; email?: unknown };
  if (typeof id === 'string' && typeof email === 'string') {
    return { id, email };
  }
  return null;
}
