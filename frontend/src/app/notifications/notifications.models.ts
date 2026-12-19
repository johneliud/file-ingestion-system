export type NotificationKind = 'success' | 'warning' | 'danger';

export interface AppNotification {
  readonly id: number;
  readonly kind: NotificationKind;
  readonly message: string;
}
