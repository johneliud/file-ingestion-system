import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { Router, provideRouter } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { NotificationsService } from '../notifications/notifications.service';
import { Dashboard } from './dashboard';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';

describe('Dashboard', () => {
  let fixture: ComponentFixture<Dashboard>;
  let httpMock: HttpTestingController;
  let router: Router;

  beforeEach(async () => {
    installFakeBroadcastChannel();
    await TestBed.configureTestingModule({
      imports: [Dashboard],
      providers: [provideHttpClientTesting(), provideRouter([])],
    }).compileComponents();

    fixture = TestBed.createComponent(Dashboard);
    httpMock = TestBed.inject(HttpTestingController);
    router = TestBed.inject(Router);
  });

  afterEach(() => {
    // Notifications close themselves on timers; clear them so no test leaks into the next.
    const service = TestBed.inject(NotificationsService);
    for (const notification of service.notifications()) {
      service.dismiss(notification.id);
    }
    httpMock.verify();
    vi.unstubAllGlobals();
  });

  /** The guard has already answered the revalidation, so the page renders what the server said. */
  async function renderWithSession(body: object | null, status = 200): Promise<void> {
    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').flush(body, { status, statusText: '' });
    // A confirmed session owns a synchronizer token, so the revalidation issues one for it.
    if (body !== null) {
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    }
    await revalidation;
    fixture.detectChanges();
  }

  it('shows the identity the server reported', async () => {
    await renderWithSession(IDENTITY);

    expect(fixture.nativeElement.textContent).toContain(IDENTITY.id);
    expect(fixture.nativeElement.textContent).toContain(IDENTITY.email);
    expect(fixture.nativeElement.querySelector('dd')?.textContent).toContain(IDENTITY.id);
  });

  it('moves focus to the heading so the route change is announced', async () => {
    await renderWithSession(IDENTITY);

    expect(document.activeElement?.id).toBe('dashboard-heading');
  });

  it('shows nothing but a message while the session is being checked', async () => {
    // The guard owns the check that lets this page be entered, so this loading state appears while a later revalidation (another tab, or the tab regaining focus) runs.
    fixture.detectChanges();
    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Checking your session');
    expect(fixture.nativeElement.querySelector('dd')).toBeNull();

    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;
    fixture.detectChanges();
  });

  it('signs out through the server and returns the visitor to sign-in', async () => {
    await renderWithSession(IDENTITY);
    const navigate = vi.spyOn(router, 'navigate').mockResolvedValue(true);

    (fixture.nativeElement.querySelector('button[type="button"]') as HTMLButtonElement).click();
    const revoked = httpMock.expectOne('/auth/sessions/current');
    expect(revoked.request.method).toBe('DELETE');
    expect(revoked.request.headers.get('API-Version')).toBe('1');
    expect(revoked.request.headers.get('X-CSRF-Token')).toBe(TOKEN);
    revoked.flush(null, { status: 204, statusText: '' });

    const revalidated = httpMock.expectOne('/auth/users/me');
    revalidated.flush({ error: 'authentication required' }, { status: 401, statusText: '' });
    await new Promise((resolve) => setTimeout(resolve, 0));
    fixture.detectChanges();

    expect(navigate).toHaveBeenCalledWith(['/login']);
    expect(TestBed.inject(AuthService).currentUser()).toBeNull();
    expect(fixture.nativeElement.textContent).toContain('You are not signed in');
  });

  it('carries no alert container of its own; the notification region owns announcements', async () => {
    await renderWithSession(IDENTITY);

    expect(fixture.nativeElement.querySelector('[role="alert"], [role="status"]')).toBeNull();
  });

  it('tells the visitor when the session expired while the page was open', async () => {
    await renderWithSession(IDENTITY);

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').flush(
      { error: 'authentication required' },
      {
        status: 401,
        statusText: '',
      },
    );
    await revalidation;
    fixture.detectChanges();

    expect(TestBed.inject(NotificationsService).notifications()[0]?.kind).toBe('warning');
    expect(TestBed.inject(NotificationsService).notifications()[0]?.message).toBe(
      'Your session has expired. Please sign in again.',
    );
    expect(fixture.nativeElement.textContent).toContain('Your session has ended');
  });

  it('reports a server that could not answer', async () => {
    await renderWithSession(IDENTITY);

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').error(new ProgressEvent('timeout'));
    await revalidation;
    fixture.detectChanges();

    // The identity stays on screen: the server never said the session was gone.
    expect(fixture.nativeElement.textContent).toContain(IDENTITY.email);
    expect(TestBed.inject(NotificationsService).notifications()[0]?.kind).toBe('danger');
    expect(TestBed.inject(NotificationsService).notifications()[0]?.message).toBe(
      'Cannot reach the server. Check your connection and try again.',
    );
  });
});
