/** Visual tone of a notification; each tone maps onto the theme's semantic color tokens. */
export type NotificationKind = 'success' | 'warning' | 'danger';

/** A transient message surfaced through the global notification region below the header. */
export interface AppNotification {
  readonly id: number;
  readonly kind: NotificationKind;
  readonly message: string;
}
