import { HttpClient, HttpErrorResponse, HttpHeaders } from '@angular/common/http';
import { DestroyRef, computed, inject, Injectable, signal } from '@angular/core';
import { Observable, catchError, map, of, switchMap, tap, throwError } from 'rxjs';

import { environment } from '../../environments/environment';
import {
  AuthError,
  AuthStatus,
  MESSAGES,
  UserIdentity,
  isAuthError,
  parseIdentity,
} from './auth.models';
import { CrossTabService } from './cross-tab.service';

/** API base path of the backend auth routes; the version travels in the header, never in the URL. */
const AUTH_BASE = '/auth';
/** Mandatory on every application API request; the backend rejects unversioned ones. */
const API_VERSION_HEADER = 'API-Version';
const API_VERSION_VALUE = '1';
/** The server accepted the credentials but cannot confirm the session it minted. */
const unconfirmedLogin: AuthError = { kind: 'contract', message: MESSAGES.invalidSubmission };

@Injectable({
  providedIn: 'root',
})
export class AuthService {
  private readonly http = inject(HttpClient);
  private readonly crossTab = inject(CrossTabService);
  private readonly destroyRef = inject(DestroyRef);

  private readonly identity = signal<UserIdentity | null>(null);
  private readonly status = signal<AuthStatus>('unknown');
  private readonly failure = signal<AuthError | null>(null);

  /** Identity the server last reported for the current session; it is UI state, never proof of authorisation. */
  readonly currentUser = this.identity.asReadonly();
  readonly authStatus = this.status.asReadonly();
  readonly error = this.failure.asReadonly();
  readonly isAuthenticated = computed(() => this.status() === 'authenticated');
  readonly isBusy = computed(() => this.status() === 'loading');

  constructor() {
    this.crossTab.onChange(() => void this.revalidate().subscribe());
    this.revalidateOnVisibility();
  }

  /** Creates an account; the backend does not sign the user in, so no identity is adopted from it. */
  register(email: string, password: string): Observable<UserIdentity> {
    this.beginRequest();
    return this.http
      .post<unknown>(this.requestUrl('/users'), { email, password }, this.versionedRequest())
      .pipe(
        map((body) => {
          const identity = this.readIdentity(body);
          this.status.set('unauthenticated');
          return identity;
        }),
        catchError((error: unknown) =>
          throwError(() => this.failWith(error, 'credentials', 'unauthenticated')),
        ),
      );
  }

  /** Signs in and returns the identity re-read from GET /auth/users/me, the only source of session truth. */
  login(email: string, password: string): Observable<UserIdentity> {
    this.beginRequest();
    return this.http
      .post<unknown>(this.requestUrl('/sessions'), { email, password }, this.versionedRequest())
      .pipe(
        switchMap(() => this.revalidate()),
        // Only a session the server confirmed is worth announcing; the payload stays credential-free.
        tap((identity) => {
          if (identity !== null) {
            this.crossTab.announce();
          }
        }),
        map((identity) => {
          if (identity === null) {
            throw unconfirmedLogin;
          }
          return identity;
        }),
        catchError((error: unknown) =>
          throwError(() => this.failWith(error, 'credentials', 'unauthenticated')),
        ),
      );
  }

  /** Ends the session and then revalidates, so the state the server reports is the state the UI shows. */
  logout(): Observable<void> {
    this.beginRequest();
    return this.http
      .delete<void>(this.requestUrl('/sessions/current'), this.versionedRequest())
      .pipe(
        switchMap(() => this.revalidate()),
        tap((identity) => {
          if (identity === null) {
            // The expected outcome of a confirmed logout; the session-expired notice would only confuse.
            this.failure.set(null);
          }
          this.crossTab.announce();
        }),
        map(() => undefined),
        catchError((error: unknown) =>
          throwError(() => this.failWith(error, 'session', this.knownStatus())),
        ),
      );
  }

  /** Asks the server who the current session belongs to and stores the answer; a 401 clears the UI state. */
  revalidate(): Observable<UserIdentity | null> {
    this.status.set('loading');
    return this.http.get<unknown>(this.requestUrl('/users/me'), this.versionedRequest()).pipe(
      map((body) => {
        const identity = this.readIdentity(body);
        this.identity.set(identity);
        this.status.set('authenticated');
        this.failure.set(null);
        return identity;
      }),
      catchError((error: unknown) => {
        if (isUnauthorized(error)) {
          const hadIdentity = this.identity() !== null;
          this.identity.set(null);
          this.status.set('unauthenticated');
          this.failure.set(
            hadIdentity ? { kind: 'session-expired', message: MESSAGES.sessionExpired } : null,
          );
          return of(null);
        }

        // The server neither confirmed nor denied the session, so the last known identity stays.
        this.failWith(error, 'session', this.knownStatus());
        return of(this.identity());
      }),
    );
  }

  private readIdentity(body: unknown): UserIdentity {
    const identity = parseIdentity(body);
    if (identity === null) {
      throw new Error(MESSAGES.unreadableResponse);
    }
    return identity;
  }

  private beginRequest(): void {
    this.status.set('loading');
    this.failure.set(null);
  }

  /** Records the failure so the UI can show it, and returns it for the caller to reject with. */
  private failWith(
    error: unknown,
    context: 'credentials' | 'session',
    statusAfterFailure: AuthStatus,
  ): AuthError {
    const failure = describeFailure(error, context);
    this.failure.set(failure);
    this.status.set(statusAfterFailure);
    return failure;
  }

  /** What the application can honestly claim after a failed request: an identity it already holds, else unknown. */
  private knownStatus(): AuthStatus {
    return this.identity() === null ? 'unknown' : 'authenticated';
  }

  private revalidateOnVisibility(): void {
    if (typeof document === 'undefined') {
      return;
    }
    const onVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        void this.revalidate().subscribe();
      }
    };
    document.addEventListener('visibilitychange', onVisibilityChange);
    this.destroyRef.onDestroy(() =>
      document.removeEventListener('visibilitychange', onVisibilityChange),
    );
  }

  private requestUrl(path: string): string {
    return `${environment.apiBaseUrl}${AUTH_BASE}${path}`;
  }

  /** Health endpoints never receive it: they are outside the versioned application API. */
  private versionedRequest(): { headers: HttpHeaders } {
    return { headers: new HttpHeaders().set(API_VERSION_HEADER, API_VERSION_VALUE) };
  }
}

function isUnauthorized(error: unknown): boolean {
  return error instanceof HttpErrorResponse && error.status === 401;
}

function describeFailure(error: unknown, context: 'credentials' | 'session'): AuthError {
  if (!(error instanceof HttpErrorResponse)) {
    return isAuthError(error) ? error : { kind: 'contract', message: MESSAGES.unreadableResponse };
  }

  if (error.status === 0) {
    return { kind: 'network', message: MESSAGES.network };
  }

  const backendMessage = backendMessageOf(error);

  switch (error.status) {
    case 401:
      return context === 'credentials'
        ? { kind: 'invalid-credentials', message: MESSAGES.invalidCredentials }
        : { kind: 'session-expired', message: MESSAGES.sessionExpired };
    case 409:
      return {
        kind: 'duplicate-email',
        message: backendMessage ?? 'That email address is already registered.',
      };
    case 422:
      return {
        kind: 'validation',
        message: backendMessage ?? 'The submitted details are invalid.',
      };
    case 400:
    case 406:
      return {
        kind: 'contract',
        message: `The server rejected this request (HTTP ${error.status}). ${
          backendMessage ?? 'The API version is not supported.'
        }`.trim(),
      };
    default:
      return { kind: 'server', message: MESSAGES.server };
  }
}

/** Backend error bodies are {"error": "<message>"}; 500 bodies stay generic so internals never surface. */
function backendMessageOf(error: HttpErrorResponse): string | null {
  const body: unknown = error.error;
  if (typeof body !== 'object' || body === null) {
    return null;
  }
  const message = (body as { error?: unknown }).error;
  return typeof message === 'string' && message.length > 0 ? message : null;
}
