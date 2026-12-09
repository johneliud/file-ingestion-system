/**
 * Test double for the BroadcastChannel the cross-tab service opens: jsdom has none, and the
 * service now requires the API, so every spec that builds it installs this fake.
 */

/** BroadcastChannel semantics the tests rely on: every peer of the same name but the sender. */
const peers = new Map<string, Set<FakeBroadcastChannel>>();

export class FakeBroadcastChannel {
  private readonly listeners = new Set<(event: MessageEvent) => void>();

  constructor(private readonly name: string) {
    const named = peers.get(name) ?? new Set<FakeBroadcastChannel>();
    named.add(this);
    peers.set(name, named);
  }

  postMessage(message: unknown): void {
    const named = peers.get(this.name) ?? new Set<FakeBroadcastChannel>();
    for (const peer of named) {
      if (peer !== this) {
        peer.emit(message);
      }
    }
  }

  addEventListener(_type: string, listener: (event: MessageEvent) => void): void {
    this.listeners.add(listener);
  }

  removeEventListener(_type: string, listener: (event: MessageEvent) => void): void {
    this.listeners.delete(listener);
  }

  close(): void {
    this.listeners.clear();
    peers.get(this.name)?.delete(this);
  }

  private emit(message: unknown): void {
    for (const listener of [...this.listeners]) {
      listener(new MessageEvent('message', { data: message }));
    }
  }
}

/** Drops channels earlier tests left behind and installs the fake as the BroadcastChannel global. */
export function installFakeBroadcastChannel(): void {
  peers.clear();
  vi.stubGlobal('BroadcastChannel', FakeBroadcastChannel);
}
