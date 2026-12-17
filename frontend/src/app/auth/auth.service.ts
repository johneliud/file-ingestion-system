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
/** Carries the per-session synchronizer token on every state-changing request. */
const CSRF_TOKEN_HEADER = 'X-CSRF-Token';
/** Response field holding the raw synchronizer token; only its hash lives on the server. */
const CSRF_TOKEN_FIELD = 'csrf_token';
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
  /** Synchronizer token of the current session; it lives in memory only and never reaches storage. */
  private csrfToken: string | null = null;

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
    return this.stateChanging((token) =>
      this.http.post<unknown>(
        this.requestUrl('/users'),
        { email, password },
        this.versionedRequest(token),
      ),
    ).pipe(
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
    return this.stateChanging((token) =>
      this.http.post<unknown>(
        this.requestUrl('/sessions'),
        { email, password },
        this.versionedRequest(token),
      ),
    ).pipe(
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
    return this.stateChanging((token) =>
      this.http.delete<void>(this.requestUrl('/sessions/current'), this.versionedRequest(token)),
    ).pipe(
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
        // The token belongs to the session the server just confirmed, so it is issued now.
        this.refreshToken();
        return identity;
      }),
      catchError((error: unknown) => {
        if (isUnauthorized(error)) {
          const hadIdentity = this.identity() !== null;
          this.identity.set(null);
          // The token belonged to the session the server just denied, so it is dead.
          this.csrfToken = null;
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

  /** Shares the session's CSRF handling with other state-changing API clients. */
  withCsrf<T>(send: (token: string | null) => Observable<T>): Observable<T> {
    return this.stateChanging(send);
  }

  /** Sends a state-changing request with the session's token, retrying once when the server rejects the token sent. */
  private stateChanging<T>(send: (token: string | null) => Observable<T>): Observable<T> {
    return this.tokenForStateChange().pipe(
      switchMap((token) =>
        send(token).pipe(
          catchError((error: unknown) =>
            isTokenRejection(error, token)
              ? this.fetchCsrfToken().pipe(switchMap((fresh) => send(fresh)))
              : throwError(() => error),
          ),
        ),
      ),
    );
  }

  /** What a state-changing request sends: the issued token, a fresh one when a session is known, else none. */
  private tokenForStateChange(): Observable<string | null> {
    if (this.csrfToken !== null) {
      return of(this.csrfToken);
    }
    // A request with no session has nothing to forge with, so the backend guards it by Origin instead.
    if (this.identity() === null) {
      return of(null);
    }
    // A token the server will not issue costs nothing but the token: the request then travels without one.
    return this.fetchCsrfToken().pipe(catchError(() => of(null)));
  }

  /** Issues the synchronizer token for the current session and keeps it for the next state-changing request. */
  private fetchCsrfToken(): Observable<string> {
    return this.http.get<unknown>(this.requestUrl('/csrf'), this.versionedRequest()).pipe(
      map((body) => readToken(body)),
      tap((token) => {
        this.csrfToken = token;
      }),
    );
  }

  /** Asks for a token after the server confirms a session; a failure only costs the token, never the session. */
  private refreshToken(): void {
    this.fetchCsrfToken().subscribe({
      error: () => undefined,
    });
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
  private versionedRequest(token: string | null = null): { headers: HttpHeaders } {
    const headers = new HttpHeaders().set(API_VERSION_HEADER, API_VERSION_VALUE);
    if (token === null) {
      return { headers };
    }
    return { headers: headers.set(CSRF_TOKEN_HEADER, token) };
  }
}

function isUnauthorized(error: unknown): boolean {
  return error instanceof HttpErrorResponse && error.status === 401;
}

/** Only a request that carried a token can be a token rejection: the backend answers every 403 identically. */
function isTokenRejection(error: unknown, carriedToken: string | null): boolean {
  return carriedToken !== null && error instanceof HttpErrorResponse && error.status === 403;
}

/** Reads the raw synchronizer token from the response body, rejecting anything the application cannot use. */
function readToken(body: unknown): string {
  const token =
    typeof body === 'object' && body !== null
      ? (body as Record<string, unknown>)[CSRF_TOKEN_FIELD]
      : null;
  if (typeof token !== 'string' || token.length === 0) {
    throw new Error(MESSAGES.unreadableResponse);
  }
  return token;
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
    // The generic answer to both a token and an Origin rejection; its body is a constant, so it carries nothing worth echoing.
    case 403:
      return { kind: 'contract', message: 'The server rejected this request (HTTP 403).' };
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
