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

  it('renders the application shell', () => {
    const { shell } = renderApp();

    expect(shell.querySelector('header nav')?.getAttribute('aria-label')).toBe('Main');
    expect(shell.querySelector('main')?.getAttribute('id')).toBe('main');
  });

  it('mounts the global notification region directly below the header', () => {
    const { shell } = renderApp();

    const header = shell.querySelector('header');
    const region = shell.querySelector('app-notifications');
    expect(region).not.toBeNull();
    expect(header?.nextElementSibling).toBe(region);
  });

  it('offers sign-in and registration to a signed-out visitor', () => {
    const navigation = renderApp().shell.querySelector('header nav');

    expect(navigation?.textContent).toContain('Create account');
    expect(navigation?.textContent).not.toContain('Dashboard');
  });

  it('offers the dashboard once the server reports a session', async () => {
    const { fixture, shell } = renderApp();

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    TestBed.inject(HttpTestingController).expectOne('/auth/users/me').flush(IDENTITY);
    // The confirmed session owns a synchronizer token, so one is issued for it.
    TestBed.inject(HttpTestingController).expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;
    fixture.detectChanges();

    const navigation = shell.querySelector('header nav');
    expect(navigation?.textContent).toContain('Dashboard');
    expect(navigation?.textContent).not.toContain('Create account');
  });
});
