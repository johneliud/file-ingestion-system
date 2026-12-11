import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { firstValueFrom } from 'rxjs';

import { FakeBroadcastChannel, installFakeBroadcastChannel } from './broadcast-channel.fake';
import { AuthService } from './auth.service';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const CREDENTIALS = { email: 'ada@example.com', password: 'correct horse battery' };
const UNAUTHENTICATED = { error: 'authentication required' };
const TOKEN = 'synchronizer-token-of-the-current-session';
const STALE_TOKEN = 'token-the-server-already-replaced';
const FRESH_TOKEN = 'token-the-server-just-issued';
/** The only payload the cross-tab channel may carry; anything else would leak session state. */
const ANNOUNCEMENT = { type: 'auth-state-changed' };
const CHANNEL_NAME = 'auth-state';

/** A hidden tab keeps its last answer; only the tab the visitor returns to re-checks. */
function setVisibility(value: DocumentVisibilityState): void {
  Object.defineProperty(document, 'visibilityState', { configurable: true, value });
}

/** Everything another tab's channel received, so a test can prove what was (not) announced. */
function observePeer(): unknown[] {
  const peer = new FakeBroadcastChannel(CHANNEL_NAME);
  const received: unknown[] = [];
  peer.addEventListener('message', (event: MessageEvent) => received.push(event.data));
  return received;
}

/** Establishes a session and the synchronizer token that belongs to it. */
async function establishSession(
  service: AuthService,
  httpMock: HttpTestingController,
): Promise<void> {
  const revalidation = firstValueFrom(service.revalidate());
  httpMock.expectOne('/auth/users/me').flush(IDENTITY);
  await revalidation;
  httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
}

describe('AuthService', () => {
  let service: AuthService;
  let httpMock: HttpTestingController;
  let originalVisibility: DocumentVisibilityState;

  beforeEach(() => {
    installFakeBroadcastChannel();
    TestBed.configureTestingModule({ providers: [provideHttpClientTesting()] });
    service = TestBed.inject(AuthService);
    httpMock = TestBed.inject(HttpTestingController);
    originalVisibility = document.visibilityState;
  });

  afterEach(() => {
    httpMock.verify();
    vi.unstubAllGlobals();
    setVisibility(originalVisibility);
  });

  describe('registration', () => {
    it('posts the credentials and sends the version header', async () => {
      const registration = firstValueFrom(
        service.register(CREDENTIALS.email, CREDENTIALS.password),
      );

      const pending = httpMock.expectOne('/auth/users');
      expect(pending.request.method).toBe('POST');
      expect(pending.request.headers.get('API-Version')).toBe('1');
      // No session exists yet, so the backend guards this request by Origin and no token is sent.
      expect(pending.request.headers.get('X-CSRF-Token')).toBeNull();
      expect(pending.request.body).toEqual(CREDENTIALS);
      pending.flush(IDENTITY, { status: 201, statusText: 'Created' });

      await expect(registration).resolves.toEqual(IDENTITY);
      // The backend does not sign the user in, so registration never adopts an identity.
      expect(service.authStatus()).toBe('unauthenticated');
      expect(service.currentUser()).toBeNull();
    });

    it('surfaces the validation message from the backend verbatim', async () => {
      const registration = firstValueFrom(service.register('ada@example.com', 'too short'));
      const failure = {
        kind: 'validation',
        message: 'invalid registration input: password must be at least 15 characters',
      };

      httpMock.expectOne('/auth/users').flush(
        { error: failure.message },
        {
          status: 422,
          statusText: '',
        },
      );

      await expect(registration).rejects.toEqual(failure);
      expect(service.error()).toEqual(failure);
      expect(service.authStatus()).toBe('unauthenticated');
    });

    it('surfaces the duplicate email conflict message', async () => {
      const registration = firstValueFrom(
        service.register('ada@example.com', CREDENTIALS.password),
      );

      httpMock.expectOne('/auth/users').flush(
        { error: 'email already exists' },
        {
          status: 409,
          statusText: '',
        },
      );

      await expect(registration).rejects.toMatchObject({
        kind: 'duplicate-email',
        message: 'email already exists',
      });
    });

    it('keeps server failures generic', async () => {
      const registration = firstValueFrom(
        service.register('ada@example.com', CREDENTIALS.password),
      );

      httpMock.expectOne('/auth/users').flush(
        { error: 'registration failed' },
        {
          status: 500,
          statusText: '',
        },
      );

      await expect(registration).rejects.toMatchObject({ kind: 'server' });
      expect(service.error()?.message).not.toContain('registration failed');
    });

    it('reports an unreachable server without inventing a version mismatch', async () => {
      const registration = firstValueFrom(
        service.register('ada@example.com', CREDENTIALS.password),
      );

      httpMock.expectOne('/auth/users').error(new ProgressEvent('network'));

      await expect(registration).rejects.toMatchObject({ kind: 'network' });
      expect(service.authStatus()).toBe('unauthenticated');
    });
  });

  describe('sign in', () => {
    it('creates the session and revalidates the identity from the server', async () => {
      const login = firstValueFrom(service.login(CREDENTIALS.email, CREDENTIALS.password));

      const posted = httpMock.expectOne('/auth/sessions');
      expect(posted.request.method).toBe('POST');
      expect(posted.request.headers.get('API-Version')).toBe('1');
      // No session exists yet, so the backend guards this request by Origin and no token is sent.
      expect(posted.request.headers.get('X-CSRF-Token')).toBeNull();
      expect(posted.request.body).toEqual(CREDENTIALS);
      posted.flush(IDENTITY, { status: 201, statusText: 'Created' });

      const revalidated = httpMock.expectOne('/auth/users/me');
      expect(revalidated.request.method).toBe('GET');
      expect(revalidated.request.headers.get('API-Version')).toBe('1');
      revalidated.flush(IDENTITY);

      // The confirmed session owns a synchronizer token, so one is issued immediately.
      const token = httpMock.expectOne('/auth/csrf');
      expect(token.request.method).toBe('GET');
      expect(token.request.headers.get('API-Version')).toBe('1');
      token.flush({ csrf_token: TOKEN });

      await expect(login).resolves.toEqual(IDENTITY);
      expect(service.authStatus()).toBe('authenticated');
      expect(service.isAuthenticated()).toBe(true);
    });

    it('maps a rejected credential to the invalid credentials message', async () => {
      const login = firstValueFrom(service.login(CREDENTIALS.email, 'wrong password'));

      httpMock.expectOne('/auth/sessions').flush(
        { error: 'invalid credentials' },
        {
          status: 401,
          statusText: '',
        },
      );

      await expect(login).rejects.toMatchObject({ kind: 'invalid-credentials' });
      expect(service.error()?.message).toBe('Incorrect email or password.');
      expect(service.isAuthenticated()).toBe(false);
      httpMock.expectNone('/auth/users/me');
    });

    it('rejects a login the server cannot confirm afterwards', async () => {
      const received = observePeer();
      const login = firstValueFrom(service.login(CREDENTIALS.email, CREDENTIALS.password));

      httpMock.expectOne('/auth/sessions').flush(IDENTITY, { status: 201, statusText: 'Created' });
      httpMock.expectOne('/auth/users/me').flush(UNAUTHENTICATED, {
        status: 401,
        statusText: '',
      });

      await expect(login).rejects.toMatchObject({ kind: 'contract' });
      expect(service.currentUser()).toBeNull();
      // A login the server could not confirm must not tell the other tabs anything.
      expect(received).toEqual([]);
    });
  });

  describe('sign out', () => {
    it('deletes the session and clears the identity the server reports', async () => {
      await establishSession(service, httpMock);

      const logout = firstValueFrom(service.logout());

      const revoked = httpMock.expectOne('/auth/sessions/current');
      expect(revoked.request.method).toBe('DELETE');
      expect(revoked.request.headers.get('API-Version')).toBe('1');
      expect(revoked.request.headers.get('X-CSRF-Token')).toBe(TOKEN);
      revoked.flush(null, { status: 204, statusText: '' });

      const revalidated = httpMock.expectOne('/auth/users/me');
      expect(revalidated.request.method).toBe('GET');
      revalidated.flush(UNAUTHENTICATED, { status: 401, statusText: '' });

      await expect(logout).resolves.toBeUndefined();
      expect(service.currentUser()).toBeNull();
      // A signed-out visitor gets no notice: they are the one who signed out.
      expect(service.error()).toBeNull();
    });

    it('reports a logout the server refused', async () => {
      await establishSession(service, httpMock);

      const logout = firstValueFrom(service.logout());
      httpMock.expectOne('/auth/sessions/current').flush(
        { error: 'logout failed' },
        {
          status: 500,
          statusText: '',
        },
      );

      await expect(logout).rejects.toMatchObject({ kind: 'server' });
      expect(service.isAuthenticated()).toBe(true);
      httpMock.expectNone('/auth/users/me');
    });

    it('retries once with a freshly issued token when the server rejects the one sent', async () => {
      const first = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      await first;
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: STALE_TOKEN });

      const logout = firstValueFrom(service.logout());

      const rejected = httpMock.expectOne('/auth/sessions/current');
      expect(rejected.request.headers.get('X-CSRF-Token')).toBe(STALE_TOKEN);
      rejected.flush({ error: 'request rejected' }, { status: 403, statusText: '' });

      const issued = httpMock.expectOne('/auth/csrf');
      issued.flush({ csrf_token: FRESH_TOKEN });

      const retried = httpMock.expectOne('/auth/sessions/current');
      expect(retried.request.headers.get('X-CSRF-Token')).toBe(FRESH_TOKEN);
      retried.flush(null, { status: 204, statusText: '' });

      httpMock.expectOne('/auth/users/me').flush(UNAUTHENTICATED, { status: 401, statusText: '' });

      await expect(logout).resolves.toBeUndefined();
      expect(service.error()).toBeNull();
    });

    it('surfaces a second rejection without trying again', async () => {
      const first = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      await first;
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: STALE_TOKEN });

      const logout = firstValueFrom(service.logout());

      const rejected = httpMock.expectOne('/auth/sessions/current');
      rejected.flush({ error: 'request rejected' }, { status: 403, statusText: '' });
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: FRESH_TOKEN });
      httpMock
        .expectOne('/auth/sessions/current')
        .flush({ error: 'request rejected' }, { status: 403, statusText: '' });

      await expect(logout).rejects.toMatchObject({ kind: 'contract' });
      // Exactly one refetch and one retry: no further request of either kind is made.
      httpMock.expectNone('/auth/csrf');
      httpMock.expectNone('/auth/sessions/current');
      expect(service.isAuthenticated()).toBe(true);
    });

    it('leaves a rejection that carried no token alone', async () => {
      const registration = firstValueFrom(
        service.register(CREDENTIALS.email, CREDENTIALS.password),
      );

      httpMock
        .expectOne('/auth/users')
        .flush({ error: 'request rejected' }, { status: 403, statusText: '' });

      await expect(registration).rejects.toMatchObject({ kind: 'contract' });
      // A pre-session rejection can only be an Origin rejection, so retrying would repeat it identically.
      httpMock.expectNone('/auth/csrf');
      httpMock.expectNone('/auth/users');
      // The wording never distinguishes a token rejection from an Origin one.
      expect(service.error()?.message).toBe('The server rejected this request (HTTP 403).');
    });
  });

  describe('session revalidation', () => {
    it('stores the identity the server reports', async () => {
      const revalidation = firstValueFrom(service.revalidate());
      const pending = httpMock.expectOne('/auth/users/me');
      expect(pending.request.headers.get('API-Version')).toBe('1');
      pending.flush(IDENTITY);

      // The confirmed session owns a token, so the revalidation issues one for it.
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });

      await expect(revalidation).resolves.toEqual(IDENTITY);
      expect(service.currentUser()).toEqual(IDENTITY);
      expect(service.authStatus()).toBe('authenticated');
      expect(service.error()).toBeNull();
    });

    it('keeps the session when a token cannot be issued for it', async () => {
      const revalidation = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      httpMock.expectOne('/auth/csrf').flush(UNAUTHENTICATED, { status: 401, statusText: '' });

      // A failed token issue costs the token only: the identity the server reported stays.
      await expect(revalidation).resolves.toEqual(IDENTITY);
      expect(service.authStatus()).toBe('authenticated');
      expect(service.currentUser()).toEqual(IDENTITY);
      expect(service.error()).toBeNull();
    });

    it('treats a rejected session as signed out and expires the notice only when one existed', async () => {
      const revalidation = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(UNAUTHENTICATED, {
        status: 401,
        statusText: '',
      });

      await expect(revalidation).resolves.toBeNull();
      expect(service.currentUser()).toBeNull();
      expect(service.authStatus()).toBe('unauthenticated');
      // A first-time visitor is simply signed out; they never had a session to lose.
      expect(service.error()).toBeNull();
    });

    it('reports an expired session for a visitor who had one', async () => {
      const first = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      await first;
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });

      const second = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(UNAUTHENTICATED, {
        status: 401,
        statusText: '',
      });
      await expect(second).resolves.toBeNull();

      expect(service.currentUser()).toBeNull();
      expect(service.error()).toEqual({
        kind: 'session-expired',
        message: 'Your session has expired. Please sign in again.',
      });
    });

    it('keeps the known identity when the server cannot answer', async () => {
      const first = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      await first;
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });

      const second = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').error(new ProgressEvent('timeout'));
      await expect(second).resolves.toEqual(IDENTITY);

      expect(service.currentUser()).toEqual(IDENTITY);
      expect(service.error()).toMatchObject({ kind: 'network' });
      expect(service.authStatus()).toBe('authenticated');
    });

    it('rejects a response that is not an identity', async () => {
      const revalidation = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush({ email: 'ada@example.com' });
      await expect(revalidation).resolves.toBeNull();

      expect(service.currentUser()).toBeNull();
      expect(service.error()?.message).toBe(
        'The server answered with a response the application cannot read.',
      );
    });

    it('surfaces a version rejection as contract drift', async () => {
      const revalidation = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(
        { error: 'unsupported API version' },
        {
          status: 406,
          statusText: '',
        },
      );

      await expect(revalidation).resolves.toBeNull();
      expect(service.error()).toMatchObject({ kind: 'contract' });
    });
  });

  describe('state synchronisation', () => {
    it('revalidates against the server when another tab announces a change', async () => {
      const first = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      await first;
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });

      new FakeBroadcastChannel(CHANNEL_NAME).postMessage(ANNOUNCEMENT);

      const revalidated = httpMock.expectOne('/auth/users/me');
      expect(revalidated.request.method).toBe('GET');
      revalidated.flush(UNAUTHENTICATED, { status: 401, statusText: '' });

      // The announcement carried no credentials, so the only way the tab learned the state was the server.
      expect(service.currentUser()).toBeNull();
    });

    it('announces a sign-in to the other tabs without any credentials', async () => {
      const received = observePeer();

      const login = firstValueFrom(service.login(CREDENTIALS.email, CREDENTIALS.password));
      httpMock.expectOne('/auth/sessions').flush(IDENTITY, { status: 201, statusText: 'Created' });
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
      await login;

      expect(received).toEqual([ANNOUNCEMENT]);
    });

    it('announces a sign-out to the other tabs without any credentials', async () => {
      const first = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      await first;
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });

      const received = observePeer();
      const logout = firstValueFrom(service.logout());
      httpMock.expectOne('/auth/sessions/current').flush(null, { status: 204, statusText: '' });
      httpMock.expectOne('/auth/users/me').flush(UNAUTHENTICATED, { status: 401, statusText: '' });
      await logout;

      expect(received).toEqual([ANNOUNCEMENT]);
    });

    it('revalidates when the tab becomes visible again', async () => {
      const first = firstValueFrom(service.revalidate());
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      await first;
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });

      setVisibility('hidden');
      document.dispatchEvent(new Event('visibilitychange'));
      httpMock.expectNone('/auth/users/me');

      setVisibility('visible');
      document.dispatchEvent(new Event('visibilitychange'));
      httpMock.expectOne('/auth/users/me').flush(IDENTITY);
      // Every confirmed session gets a token of its own, so the reissued one replaces the stored one.
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: FRESH_TOKEN });
    });
  });

  describe('loading state', () => {
    it('reports a pending request', async () => {
      const registration = firstValueFrom(
        service.register('ada@example.com', CREDENTIALS.password),
      );

      expect(service.authStatus()).toBe('loading');
      expect(service.isBusy()).toBe(true);

      httpMock.expectOne('/auth/users').flush(IDENTITY, { status: 201, statusText: 'Created' });
      await expect(registration).resolves.toEqual(IDENTITY);
    });
  });
});
