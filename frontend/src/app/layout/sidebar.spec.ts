import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { Component } from '@angular/core';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { Router, provideRouter } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { AppSidebar } from './sidebar';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';

@Component({
  selector: 'app-sidebar-host',
  imports: [AppSidebar],
  template: `<app-sidebar />`,
})
class SidebarHost {}

describe('AppSidebar', () => {
  let fixture: ComponentFixture<SidebarHost>;
  let httpMock: HttpTestingController;
  let router: Router;

  beforeEach(async () => {
    installFakeBroadcastChannel();
    await TestBed.configureTestingModule({
      imports: [SidebarHost],
      providers: [
        provideHttpClientTesting(),
        provideRouter([
          { path: '', component: SidebarHost },
          { path: 'dashboard', component: SidebarHost },
          { path: 'library', component: SidebarHost },
          { path: 'login', component: SidebarHost },
        ]),
      ],
    }).compileComponents();

    fixture = TestBed.createComponent(SidebarHost);
    httpMock = TestBed.inject(HttpTestingController);
    router = TestBed.inject(Router);
  });

  afterEach(() => {
    httpMock.verify();
    vi.unstubAllGlobals();
  });

  async function establishSession(): Promise<void> {
    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;
    await router.navigate(['/dashboard']);
    fixture.detectChanges();
    // RouterLinkActive applies its classes and aria-current in a queued microtask.
    await new Promise((resolve) => setTimeout(resolve, 0));
    fixture.detectChanges();
  }

  function sidebarElement(): HTMLElement {
    return fixture.nativeElement as HTMLElement;
  }

  function railLink(path: string): HTMLAnchorElement | null {
    return sidebarElement().querySelector(`aside nav a[href="${path}"]`);
  }

  it('navigates between the dashboard pages from the rail', () => {
    fixture.detectChanges();

    const links = [...sidebarElement().querySelectorAll<HTMLAnchorElement>('aside nav a')].map(
      (link) => link.getAttribute('routerLink'),
    );
    expect(links).toEqual(['/dashboard', '/library']);
  });

  it('keeps its labels available to assistive technology while they are visually hidden', () => {
    fixture.detectChanges();

    const labels = [
      ...sidebarElement().querySelectorAll<HTMLSpanElement>('aside span.sr-only'),
    ].map((span) => span.textContent.trim());
    expect(labels).toEqual(['Dashboard', 'Library', 'Sign out']);
  });

  it('marks the current page link with aria-current', async () => {
    await establishSession();

    expect(railLink('/dashboard')?.getAttribute('aria-current')).toBe('page');
    expect(railLink('/library')?.getAttribute('aria-current')).toBeNull();

    await router.navigate(['/library']);
    fixture.detectChanges();
    await new Promise((resolve) => setTimeout(resolve, 0));
    fixture.detectChanges();

    expect(railLink('/library')?.getAttribute('aria-current')).toBe('page');
    expect(railLink('/dashboard')?.getAttribute('aria-current')).toBeNull();
    expect(railLink('/library')?.classList.contains('bg-primary-soft')).toBe(true);
  });

  it('signs out through the server and returns the visitor to sign-in', async () => {
    await establishSession();
    const navigate = vi.spyOn(router, 'navigate').mockResolvedValue(true);

    (sidebarElement().querySelector('aside button[type="button"]') as HTMLButtonElement).click();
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
  });
});
