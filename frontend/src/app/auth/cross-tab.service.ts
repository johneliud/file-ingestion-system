import { Injectable } from '@angular/core';

/** Every message on this channel only announces *that* auth state changed; never a session or a token. */
const AUTH_STATE_CHANGED = { type: 'auth-state-changed' } as const;
const CHANNEL_NAME = 'auth-state';

@Injectable({
  providedIn: 'root',
})
export class CrossTabService {
  private readonly channel = new BroadcastChannel(CHANNEL_NAME);

  /** Tells the other tabs to revalidate against the server; they learn the state themselves. */
  announce(): void {
    this.channel.postMessage(AUTH_STATE_CHANGED);
  }

  /** Invokes the listener whenever another tab announces a change. */
  onChange(listener: () => void): void {
    const onMessage = (event: MessageEvent) => {
      if (isAnnouncement(event.data)) {
        listener();
      }
    };
    this.channel.addEventListener('message', onMessage);
  }
}

function isAnnouncement(message: unknown): boolean {
  return (
    typeof message === 'object' &&
    message !== null &&
    (message as { type?: unknown }).type === AUTH_STATE_CHANGED.type
  );
}
