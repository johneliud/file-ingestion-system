import { Injectable, signal } from '@angular/core';

import { AppNotification, NotificationKind } from './notifications.models';

/** How long a notification stays on screen before it closes itself. */
export const NOTIFICATION_DURATION_MS = 3000;

@Injectable({
  providedIn: 'root',
})
export class NotificationsService {
  private nextId = 0;
  private readonly timers = new Map<number, ReturnType<typeof setTimeout>>();
  private readonly live = signal<readonly AppNotification[]>([]);

  readonly notifications = this.live.asReadonly();

  success(message: string): void {
    this.publish('success', message);
  }

  warning(message: string): void {
    this.publish('warning', message);
  }

  danger(message: string): void {
    this.publish('danger', message);
  }

  dismiss(id: number): void {
    const timer = this.timers.get(id);
    if (timer !== undefined) {
      clearTimeout(timer);
      this.timers.delete(id);
    }
    this.live.update((list) => list.filter((notification) => notification.id !== id));
  }

  private publish(kind: NotificationKind, message: string): void {
    const id = ++this.nextId;
    this.live.update((list) => [...list, { id, kind, message }]);
    // The notification owns its disappearance, so a visitor who never interacts still sees it leave.
    this.timers.set(
      id,
      setTimeout(() => this.dismiss(id), NOTIFICATION_DURATION_MS),
    );
  }
}
