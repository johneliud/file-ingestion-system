import { Component, inject } from '@angular/core';

import { AppNotification, NotificationKind } from './notifications.models';
import { NotificationsService } from './notifications.service';

@Component({
  selector: 'app-notifications',
  templateUrl: './notifications.html',
  styles: `
    /* Anchors the region to the sticky header's bottom edge so toasts always sit below it. */
    :host {
      position: absolute;
      inset-inline: 0;
      top: 100%;
      pointer-events: none;
    }
  `,
})
export class Notifications {
  private readonly service = inject(NotificationsService);

  protected readonly notifications = this.service.notifications;

  /** Tone classes stay on the theme's semantic tokens so light and dark modes keep working. */
  protected readonly toneClasses: Record<NotificationKind, string> = {
    success: 'border-success/40 bg-success-bg text-success-fg',
    warning: 'border-warning/40 bg-warning-bg text-warning-fg',
    danger: 'border-danger/40 bg-danger-bg text-danger-fg',
  };

  protected dismiss(notification: AppNotification): void {
    this.service.dismiss(notification.id);
  }
}
