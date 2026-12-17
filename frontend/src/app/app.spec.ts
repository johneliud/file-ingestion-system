import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { App } from './app';
import { installFakeBroadcastChannel } from './auth/broadcast-channel.fake';
import { AuthService } from './auth/auth.service';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';

describe('App', () => {
  beforeEach(async () => {
    installFakeBroadcastChannel();
    await TestBed.configureTestingModule({
      imports: [App],
      providers: [provideRouter([]), provideHttpClientTesting()],
    }).compileComponents();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function renderApp(): { fixture: ComponentFixture<App>; shell: HTMLElement } {
    const fixture = TestBed.createComponent(App);
    fixture.detectChanges();
    return { fixture, shell: fixture.nativeElement as HTMLElement };
  }

  async function establishSession(): Promise<{
    fixture: ComponentFixture<App>;
    shell: HTMLElement;
  }> {
    const rendered = renderApp();

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    TestBed.inject(HttpTestingController).expectOne('/auth/users/me').flush(IDENTITY);
    // The confirmed session owns a synchronizer token, so one is issued for it.
    TestBed.inject(HttpTestingController).expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;
    rendered.fixture.detectChanges();
    return rendered;
  }

  it('renders the application shell with the reusable header', () => {
    const { shell } = renderApp();

    expect(shell.querySelector('app-header')).not.toBeNull();
    expect(shell.querySelector('header a[aria-label="File Ingestion System home"]')).not.toBeNull();
    expect(shell.querySelector('main')?.getAttribute('id')).toBe('main');
  });

  it('mounts the global notification region directly below the header', () => {
    const { shell } = renderApp();

    const headerHost = shell.querySelector('app-header');
    const region = shell.querySelector('app-notifications');
    expect(region).not.toBeNull();
    expect(headerHost?.nextElementSibling).toBe(region);
  });

  it('offers a signed-out visitor the plain header without the dashboard sidebar', () => {
    const { shell } = renderApp();

    expect(shell.querySelector('app-sidebar')).toBeNull();
    expect(shell.querySelector('nav')).toBeNull();
    expect(shell.querySelector('header nav')).toBeNull();
  });

  it('shows the dashboard sidebar with navigation and sign-out once a session exists', async () => {
    const { shell } = await establishSession();

    const sidebar = shell.querySelector('app-sidebar');
    expect(sidebar).not.toBeNull();

    const navigation = sidebar?.querySelector('aside nav');
    expect(navigation?.getAttribute('aria-label')).toBe('Main');

    const links = [...(navigation?.querySelectorAll('a') ?? [])].map((link) =>
      link.getAttribute('routerLink'),
    );
    expect(links).toEqual(['/dashboard', '/library']);

    const signOut = sidebar?.querySelector('button[type="button"]');
    expect(signOut?.textContent).toContain('Sign out');

    expect(shell.querySelector('header nav')).toBeNull();
    expect(shell.querySelector('app-header button')).toBeNull();
  });
});
