import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { Router, provideRouter } from '@angular/router';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { NotificationsService } from '../notifications/notifications.service';
import { Register } from './register';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const LONG_PASSWORD = 'correct horse battery staple';

/** Lets the submission action finish before the template is inspected again. */
async function settle(fixture: ComponentFixture<unknown>): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0));
  fixture.detectChanges();
}

describe('Register', () => {
  let fixture: ComponentFixture<Register>;
  let page: RegisterPage;
  let httpMock: HttpTestingController;
  let router: Router;
  let notifications: NotificationsService;

  beforeEach(async () => {
    installFakeBroadcastChannel();
    await TestBed.configureTestingModule({
      imports: [Register],
      providers: [provideHttpClientTesting(), provideRouter([])],
    }).compileComponents();

    fixture = TestBed.createComponent(Register);
    page = new RegisterPage(fixture);
    httpMock = TestBed.inject(HttpTestingController);
    router = TestBed.inject(Router);
    notifications = TestBed.inject(NotificationsService);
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

  it('shows the password policy next to the password field', () => {
    fixture.detectChanges();

    expect(page.text('#password-policy')).toContain('15');
    expect(page.text('#password-policy')).toContain('128');
    expect(page.input('email').getAttribute('autocomplete')).toBe('email');
    expect(page.input('password').getAttribute('autocomplete')).toBe('new-password');
  });

  it('carries no alert container of its own; the notification region owns announcements', () => {
    fixture.detectChanges();

    expect(fixture.nativeElement.querySelector('[role="alert"], [role="status"]')).toBeNull();
  });

  it('explains a too-short password before anything is sent', () => {
    fixture.detectChanges();
    page.setField('email', IDENTITY.email);
    page.setField('password', 'short');
    page.blur('password');

    expect(page.error('password-error')).toBe('Use at least 15 characters.');
    expect(notifications.notifications()).toHaveLength(0);
    httpMock.expectNone('/auth/users');
  });

  it('explains a password that is longer than the backend accepts', () => {
    fixture.detectChanges();
    page.setField('email', IDENTITY.email);
    page.setField('password', 'x'.repeat(129));
    page.blur('password');

    expect(page.error('password-error')).toBe('Use at most 128 characters.');
    httpMock.expectNone('/auth/users');
  });

  it('shows the validation message the server answers with, verbatim', async () => {
    // The client mirrors the backend policy, so this path covers a server that is stricter than the form.
    const rejection = 'invalid registration input: password must be at least 15 characters';
    fixture.detectChanges();
    page.setField('email', IDENTITY.email);
    page.setField('password', LONG_PASSWORD);

    await page.submit();
    const pending = httpMock.expectOne('/auth/users');
    expect(pending.request.headers.get('API-Version')).toBe('1');
    expect(pending.request.body).toEqual({ email: IDENTITY.email, password: LONG_PASSWORD });
    pending.flush({ error: rejection }, { status: 422, statusText: '' });
    await settle(fixture);

    expect(notifications.notifications()).toHaveLength(1);
    expect(notifications.notifications()[0]?.kind).toBe('danger');
    expect(notifications.notifications()[0]?.message).toBe(rejection);
    expect(page.input('email').value).toBe(IDENTITY.email);
    expect(page.input('password').value).toBe(LONG_PASSWORD);
  });

  it('reports an email address that is already registered', async () => {
    fixture.detectChanges();
    page.setField('email', IDENTITY.email);
    page.setField('password', LONG_PASSWORD);

    await page.submit();
    httpMock.expectOne('/auth/users').flush(
      { error: 'email already exists' },
      {
        status: 409,
        statusText: '',
      },
    );
    await settle(fixture);

    expect(notifications.notifications()[0]?.kind).toBe('danger');
    expect(notifications.notifications()[0]?.message).toBe('email already exists');
  });

  it('does not send anything while the form is invalid', async () => {
    fixture.detectChanges();
    page.setField('email', 'not-an-email');
    page.setField('password', 'short');

    await page.submit();
    await settle(fixture);

    expect(httpMock.match(() => true)).toHaveLength(0);
    expect(page.error('email-error')).toBe(
      'Enter a valid email address, such as name@example.com.',
    );
  });

  it('announces a server rejection through the global notifications', async () => {
    fixture.detectChanges();
    page.setField('email', IDENTITY.email);
    page.setField('password', LONG_PASSWORD);

    await page.submit();
    httpMock
      .expectOne('/auth/users')
      .flush({ error: 'email already exists' }, { status: 409, statusText: '' });
    await settle(fixture);

    expect(notifications.notifications()[0]?.message).toBe('email already exists');
    expect(fixture.nativeElement.querySelector('[role="alert"]')).toBeNull();
  });

  it('sends the visitor to sign-in after the account is created', async () => {
    const navigate = vi.spyOn(router, 'navigate');
    fixture.detectChanges();
    page.setField('email', IDENTITY.email);
    page.setField('password', LONG_PASSWORD);

    await page.submit();
    const pending = httpMock.expectOne('/auth/users');
    expect(pending.request.method).toBe('POST');
    pending.flush(IDENTITY, { status: 201, statusText: 'Created' });
    await settle(fixture);

    expect(navigate).toHaveBeenCalledWith(['/login'], {
      queryParams: { registered: IDENTITY.email },
    });
    // Registration never signs the visitor in.
    expect(TestBed.inject(AuthService).isAuthenticated()).toBe(false);
  });

  it('disables the submit button while the server is answering', async () => {
    // Navigating on success is covered above; here the router must not run.
    const navigate = vi.spyOn(router, 'navigate').mockResolvedValue(true);
    fixture.detectChanges();
    page.setField('email', IDENTITY.email);
    page.setField('password', LONG_PASSWORD);

    await page.submit();

    expect(page.submitButton().disabled).toBe(true);
    expect(page.submitButton().textContent).toContain('Creating account');

    httpMock.expectOne('/auth/users').flush(IDENTITY, { status: 201, statusText: 'Created' });
    await settle(fixture);

    expect(page.submitButton().disabled).toBe(false);
    expect(page.submitButton().textContent).toContain('Create account');
    expect(navigate).toHaveBeenCalled();
  });
});

/** Small page object so the assertions read like the interaction they describe. */
class RegisterPage {
  constructor(private readonly fixture: ComponentFixture<Register>) {}

  private query<T extends HTMLElement>(selector: string): T {
    return this.fixture.nativeElement.querySelector(selector) as T;
  }

  input(name: string): HTMLInputElement {
    return this.query<HTMLInputElement>(`#${name}`);
  }

  text(selector: string): string {
    return this.query<HTMLElement>(selector).textContent?.trim() ?? '';
  }

  error(id: string): string {
    const element = this.fixture.nativeElement.querySelector(`#${id}`);
    return element === null ? '' : (element.textContent ?? '').trim();
  }

  setField(name: string, value: string): void {
    const input = this.input(name);
    input.value = value;
    input.dispatchEvent(new Event('input', { bubbles: true }));
    this.fixture.detectChanges();
  }

  blur(name: string): void {
    this.input(name).dispatchEvent(new FocusEvent('blur', { bubbles: true }));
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
