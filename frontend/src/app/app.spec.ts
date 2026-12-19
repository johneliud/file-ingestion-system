import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { App } from './app';
import { installFakeBroadcastChannel } from './auth/broadcast-channel.fake';
import { AuthService } from './auth/auth.service';
import { DocumentsLiveService } from './documents/documents-live.service';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';

/** A stream that stays open until the shell stops it, so no timestamp is needed. */
function openStream(): ReadableStream<Uint8Array> {
  return new ReadableStream<Uint8Array>({ start() {} });
}

describe('App', () => {
  beforeEach(async () => {
    installFakeBroadcastChannel();
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.reject(new TypeError('no backend here'))),
    );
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

  it('subscribes to the document event stream for an established session', async () => {
    const fetchMock = vi.mocked(fetch);
    fetchMock.mockImplementation(() =>
      Promise.resolve(
        new Response(openStream(), {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream' },
        }),
      ),
    );
    const { fixture } = await establishSession();

    // The authoritative read the connection opens with, before any event is applied.
    TestBed.inject(HttpTestingController).expectOne('/documents').flush({ documents: [] });
    fixture.detectChanges();

    expect(fetchMock).toHaveBeenCalledWith(
      '/documents/events',
      expect.objectContaining({
        method: 'GET',
        headers: expect.objectContaining({ 'API-Version': '1', Accept: 'text/event-stream' }),
        credentials: 'include',
      }),
    );
    expect(TestBed.inject(DocumentsLiveService).liveStatus()).toBe('live');

    const request = fetchMock.mock.calls[0]?.[1] as RequestInit | undefined;
    fixture.destroy();
    expect((request?.signal as AbortSignal | undefined)?.aborted).toBe(true);
  });

  it('stops the document event stream once the session ends', async () => {
    vi.mocked(fetch).mockImplementation(() =>
      Promise.resolve(
        new Response(openStream(), {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream' },
        }),
      ),
    );
    const { fixture } = await establishSession();
    TestBed.inject(HttpTestingController).expectOne('/documents').flush({ documents: [] });
    fixture.detectChanges();

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    TestBed.inject(HttpTestingController)
      .expectOne('/auth/users/me')
      .flush({ error: 'authentication required' }, { status: 401, statusText: '' });
    await revalidation;
    fixture.detectChanges();

    expect(TestBed.inject(DocumentsLiveService).liveStatus()).toBe('idle');
  });
});
