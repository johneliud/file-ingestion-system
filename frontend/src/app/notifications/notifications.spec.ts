import { ComponentFixture, TestBed } from '@angular/core/testing';

import { Notifications } from './notifications';
import { NOTIFICATION_DURATION_MS, NotificationsService } from './notifications.service';

describe('NotificationsService', () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  function latest(service: NotificationsService) {
    const list = service.notifications();
    return list[list.length - 1];
  }

  it('publishes each kind with its message', () => {
    const service = new NotificationsService();

    service.success('Account created for ada@example.com.');
    service.warning('Your session has expired. Please sign in again.');
    service.danger('Incorrect email or password.');

    const list = service.notifications();
    expect(list.map((notification) => notification.kind)).toEqual(['success', 'warning', 'danger']);
    expect(list.map((notification) => notification.message)).toEqual([
      'Account created for ada@example.com.',
      'Your session has expired. Please sign in again.',
      'Incorrect email or password.',
    ]);
    expect(new Set(list.map((notification) => notification.id)).size).toBe(3);
  });

  it('closes every notification by itself after three seconds', () => {
    const service = new NotificationsService();
    service.success('one');
    service.danger('two');

    vi.advanceTimersByTime(NOTIFICATION_DURATION_MS - 1);
    expect(service.notifications()).toHaveLength(2);

    vi.advanceTimersByTime(1);
    expect(service.notifications()).toHaveLength(0);
  });

  it('removes only the notification a visitor dismisses', () => {
    const service = new NotificationsService();
    service.success('keep');
    const dismissed = latest(service).id;
    service.danger('lose');

    service.dismiss(dismissed);

    const list = service.notifications();
    expect(list).toHaveLength(1);
    expect(list[0]?.message).toBe('lose');
  });

  it('keeps a dismissed notification gone when its own timer fires', () => {
    const service = new NotificationsService();
    service.warning('Your session has expired. Please sign in again.');
    service.dismiss(latest(service).id);

    vi.advanceTimersByTime(NOTIFICATION_DURATION_MS);

    expect(service.notifications()).toHaveLength(0);
  });
});

describe('Notifications', () => {
  let fixture: ComponentFixture<Notifications>;
  let service: NotificationsService;

  beforeEach(async () => {
    vi.useFakeTimers();
    await TestBed.configureTestingModule({ imports: [Notifications] }).compileComponents();

    service = TestBed.inject(NotificationsService);
    fixture = TestBed.createComponent(Notifications);
    fixture.detectChanges();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  function cards(): HTMLElement[] {
    return Array.from(
      fixture.nativeElement.querySelectorAll(
        '[role="status"], [role="alert"]',
      ) as NodeListOf<HTMLElement>,
    );
  }

  it('renders live notifications with the tone of their kind', () => {
    service.success('Account created for ada@example.com.');
    service.danger('Incorrect email or password.');
    fixture.detectChanges();

    const rendered = cards();
    expect(rendered).toHaveLength(2);
    expect(rendered[0]?.getAttribute('role')).toBe('status');
    expect(rendered[0]?.className).toContain('bg-success-bg');
    expect(rendered[1]?.getAttribute('role')).toBe('alert');
    expect(rendered[1]?.className).toContain('bg-danger-bg');
    expect(rendered[1]?.textContent).toContain('Incorrect email or password.');
  });

  it('caps the width for phones and large screens and lets the text wrap', () => {
    service.danger('Something went wrong on our side. Please try again later.');
    fixture.detectChanges();

    const card = cards()[0];
    expect(card?.className).toContain('max-w-[75vw]');
    expect(card?.className).toContain('lg:max-w-[25vw]');
    expect(card?.querySelector('span')?.className).toContain('wrap-break-word');
  });

  it('closes a notification from its dismiss button', () => {
    service.warning('Your session has expired. Please sign in again.');
    fixture.detectChanges();

    const dismiss = fixture.nativeElement.querySelector(
      'button[aria-label="Dismiss notification"]',
    ) as HTMLButtonElement;
    dismiss.click();
    fixture.detectChanges();

    expect(cards()).toHaveLength(0);
    expect(service.notifications()).toHaveLength(0);
  });

  it('leaves nothing behind once every notification closed itself', () => {
    service.success('Account created for ada@example.com.');
    fixture.detectChanges();
    expect(cards()).toHaveLength(1);

    vi.advanceTimersByTime(NOTIFICATION_DURATION_MS);
    fixture.detectChanges();

    expect(cards()).toHaveLength(0);
    expect(service.notifications()).toHaveLength(0);
  });
});
