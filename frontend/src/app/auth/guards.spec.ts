import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import {
  ActivatedRouteSnapshot,
  CanActivateFn,
  GuardResult,
  Router,
  RouterStateSnapshot,
  provideRouter,
} from '@angular/router';
import { Observable, firstValueFrom } from 'rxjs';

import { installFakeBroadcastChannel } from './broadcast-channel.fake';
import { authGuard, guestGuard } from './guards';
import { AuthService } from './auth.service';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const UNAUTHENTICATED = { error: 'authentication required' };
const TOKEN = 'synchronizer-token-of-the-current-session';

/** Guards read only the attempted URL; everything else about a snapshot is irrelevant to them. */
function state(url: string): RouterStateSnapshot {
  return { url } as RouterStateSnapshot;
}

function snapshot(): ActivatedRouteSnapshot {
  return {} as ActivatedRouteSnapshot;
}

/** CanActivateFn covers every asynchronous form; both guards in this suite return an observable. */
function runGuard(guard: CanActivateFn, url: string): Promise<GuardResult> {
  // Guards run inside an injection context in the router, so the test has to reproduce it.
  const result = TestBed.runInInjectionContext(() => guard(snapshot(), state(url)));
  return firstValueFrom(result as Observable<GuardResult>);
}

describe('route guards', () => {
  let httpMock: HttpTestingController;
  let router: Router;

  beforeEach(() => {
    installFakeBroadcastChannel();
    TestBed.configureTestingModule({
      providers: [provideRouter([]), provideHttpClientTesting()],
    });
    httpMock = TestBed.inject(HttpTestingController);
    router = TestBed.inject(Router);
  });

  afterEach(() => {
    httpMock.verify();
    vi.unstubAllGlobals();
  });

  function answerRevalidation(body: object | null, status = 200): void {
    httpMock.expectOne('/auth/users/me').flush(body, { status, statusText: '' });
  }

  /** A confirmed session owns a synchronizer token, so the revalidation issues one for it. */
  function answerToken(): void {
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
  }

  describe('authGuard', () => {
    it('asks the server and allows the authenticated visitor', async () => {
      const allowed = runGuard(authGuard, '/dashboard');
      answerRevalidation(IDENTITY);
      answerToken();

      await expect(allowed).resolves.toBe(true);
    });

    it('redirects a signed-out visitor to sign-in with a return URL', async () => {
      const allowed = runGuard(authGuard, '/dashboard');
      answerRevalidation(UNAUTHENTICATED, 401);

      expect(await allowed).toEqual(
        router.createUrlTree(['/login'], { queryParams: { returnUrl: '/dashboard' } }),
      );
    });

    it('drops an identity the server no longer confirms', async () => {
      const auth = TestBed.inject(AuthService);
      const first = firstValueFrom(auth.revalidate());
      answerRevalidation(IDENTITY);
      answerToken();
      await first;

      const allowed = runGuard(authGuard, '/dashboard');
      answerRevalidation(UNAUTHENTICATED, 401);

      expect(await allowed).toEqual(
        router.createUrlTree(['/login'], { queryParams: { returnUrl: '/dashboard' } }),
      );
      expect(auth.currentUser()).toBeNull();
      expect(auth.error()?.kind).toBe('session-expired');
    });
  });

  describe('guestGuard', () => {
    it('keeps a signed-out visitor on the sign-in screen', async () => {
      const allowed = runGuard(guestGuard, '/login');
      answerRevalidation(UNAUTHENTICATED, 401);

      await expect(allowed).resolves.toBe(true);
    });

    it('sends an authenticated visitor to the dashboard', async () => {
      const allowed = runGuard(guestGuard, '/login');
      answerRevalidation(IDENTITY);
      answerToken();

      expect(await allowed).toEqual(router.createUrlTree(['/dashboard']));
    });
  });
});
