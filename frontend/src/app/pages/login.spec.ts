import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { ActivatedRoute, Router, provideRouter } from '@angular/router';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { Login } from './login';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';

describe('Login', () => {
  let fixture: ComponentFixture<Login>;
  let page: LoginPage;
  let httpMock: HttpTestingController;
  let router: Router;
  let queryParams: Map<string, string>;

  beforeEach(async () => {
    installFakeBroadcastChannel();
    queryParams = new Map();
    await TestBed.configureTestingModule({
      imports: [Login],
      providers: [
        provideHttpClientTesting(),
        provideRouter([]),
        {
          provide: ActivatedRoute,
          useValue: { snapshot: { queryParamMap: { get: (key: string) => queryParams.get(key) } } },
        },
      ],
    }).compileComponents();

    fixture = TestBed.createComponent(Login);
    page = new LoginPage(fixture);
    httpMock = TestBed.inject(HttpTestingController);
    router = TestBed.inject(Router);
  });

  afterEach(() => {
    httpMock.verify();
    vi.unstubAllGlobals();
  });

  async function signIn(): Promise<void> {
    await page.submit();
    httpMock.expectOne('/auth/sessions').flush(IDENTITY, { status: 201, statusText: 'Created' });
    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await settle(fixture);
  }

  it('asks for the email address and the password', () => {
    fixture.detectChanges();

    expect(page.input('login-email').getAttribute('autocomplete')).toBe('email');
    expect(page.input('login-password').getAttribute('autocomplete')).toBe('current-password');
    expect(page.submitButton().textContent).toContain('Sign in');
  });

  it('explains a malformed email address without sending anything', async () => {
    fixture.detectChanges();
    page.setField('login-email', 'not-an-email');
    page.setField('login-password', 'correct horse battery');

    await page.submit();
    await settle(fixture);

    expect(httpMock.match(() => true)).toHaveLength(0);
    expect(page.error('email-error')).toBe(
      'Enter a valid email address, such as name@example.com.',
    );
  });

  it('reports invalid credentials and keeps what the visitor typed', async () => {
    fixture.detectChanges();
    page.setField('login-email', IDENTITY.email);
    page.setField('login-password', 'correct horse battery');

    await page.submit();
    const posted = httpMock.expectOne('/auth/sessions');
    expect(posted.request.method).toBe('POST');
    expect(posted.request.headers.get('API-Version')).toBe('1');
    expect(posted.request.body).toEqual({
      email: IDENTITY.email,
      password: 'correct horse battery',
    });
    posted.flush({ error: 'invalid credentials' }, { status: 401, statusText: '' });
    await settle(fixture);

    expect(page.alert()).toBe('Incorrect email or password.');
    expect(page.input('login-email').value).toBe(IDENTITY.email);
    expect(page.input('login-password').value).toBe('correct horse battery');
    httpMock.expectNone('/auth/users/me');
  });

  it('moves focus to the failure message when the server rejects the credentials', async () => {
    fixture.detectChanges();
    page.setField('login-email', IDENTITY.email);
    page.setField('login-password', 'correct horse battery');

    await page.submit();
    httpMock
      .expectOne('/auth/sessions')
      .flush({ error: 'invalid credentials' }, { status: 401, statusText: '' });
    await settle(fixture);

    expect(page.alert()).toBe('Incorrect email or password.');
    expect(document.activeElement?.getAttribute('role')).toBe('alert');
  });

  it('takes the visitor to the dashboard once the server confirms the session', async () => {
    const navigateByUrl = vi.spyOn(router, 'navigateByUrl').mockResolvedValue(true);
    fixture.detectChanges();
    page.setField('login-email', IDENTITY.email);
    page.setField('login-password', 'correct horse battery');

    await signIn();

    expect(navigateByUrl).toHaveBeenCalledWith('/dashboard');
    expect(TestBed.inject(AuthService).currentUser()).toEqual(IDENTITY);
  });

  it('returns the visitor to a return URL inside this application', async () => {
    queryParams.set('returnUrl', '/dashboard?tab=files');
    const navigateByUrl = vi.spyOn(router, 'navigateByUrl').mockResolvedValue(true);
    fixture.detectChanges();
    page.setField('login-email', IDENTITY.email);
    page.setField('login-password', 'correct horse battery');

    await signIn();

    expect(navigateByUrl).toHaveBeenCalledWith('/dashboard?tab=files');
  });

  it('sends a visitor who was promised another origin to the dashboard instead', async () => {
    // A browser reads the backslash as a forward slash, so /\evil.com leaves this application.
    queryParams.set('returnUrl', '/\\evil.com');
    const navigateByUrl = vi.spyOn(router, 'navigateByUrl').mockResolvedValue(true);
    fixture.detectChanges();
    page.setField('login-email', IDENTITY.email);
    page.setField('login-password', 'correct horse battery');

    await signIn();

    expect(navigateByUrl).toHaveBeenCalledWith('/dashboard');
  });

  it('keeps the sign-in button disabled while the server is answering', async () => {
    vi.spyOn(router, 'navigateByUrl').mockResolvedValue(true);
    fixture.detectChanges();
    page.setField('login-email', IDENTITY.email);
    page.setField('login-password', 'correct horse battery');

    await page.submit();
    httpMock.expectOne('/auth/sessions').flush(IDENTITY, { status: 201, statusText: 'Created' });

    expect(page.submitButton().disabled).toBe(true);
    expect(page.submitButton().textContent).toContain('Signing in');

    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await settle(fixture);

    expect(page.submitButton().disabled).toBe(false);
  });
});

/** Lets the submission action finish before the template is inspected again. */
async function settle(fixture: ComponentFixture<unknown>): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0));
  fixture.detectChanges();
}

class LoginPage {
  constructor(private readonly fixture: ComponentFixture<Login>) {}

  private query<T extends HTMLElement>(selector: string): T {
    return this.fixture.nativeElement.querySelector(selector) as T;
  }

  input(id: string): HTMLInputElement {
    return this.query<HTMLInputElement>(`#${id}`);
  }

  error(id: string): string {
    const element = this.fixture.nativeElement.querySelector(`#${id}`);
    return element === null ? '' : (element.textContent ?? '').trim();
  }

  alert(): string | null {
    const alert = this.fixture.nativeElement.querySelector('[role="alert"]');
    return alert === null ? null : (alert.textContent ?? '').trim();
  }

  setField(id: string, value: string): void {
    const input = this.input(id);
    input.value = value;
    input.dispatchEvent(new Event('input', { bubbles: true }));
    this.fixture.detectChanges();
  }

  submitButton(): HTMLButtonElement {
    return this.query<HTMLButtonElement>('button[type="submit"]');
  }

  async submit(): Promise<void> {
    this.query<HTMLFormElement>('form').dispatchEvent(
      new Event('submit', { bubbles: true, cancelable: true }),
    );
    await Promise.resolve();
    await Promise.resolve();
    this.fixture.detectChanges();
  }
}
