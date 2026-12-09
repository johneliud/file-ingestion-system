import { TestBed } from '@angular/core/testing';

import { FakeBroadcastChannel, installFakeBroadcastChannel } from './broadcast-channel.fake';
import { CrossTabService } from './cross-tab.service';

/** The only shape the channel carries; anything else on it must be ignored. */
const ANNOUNCEMENT = { type: 'auth-state-changed' };
const CHANNEL_NAME = 'auth-state';

describe('CrossTabService', () => {
  beforeEach(() => {
    TestBed.configureTestingModule({});
    installFakeBroadcastChannel();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('announces nothing but the invalidation signal', () => {
    const otherTab = new CrossTabService();
    const peer = new FakeBroadcastChannel(CHANNEL_NAME);
    const received: unknown[] = [];
    peer.addEventListener('message', (event: MessageEvent) => received.push(event.data));

    otherTab.announce();

    expect(received).toEqual([ANNOUNCEMENT]);
  });

  it('does not notify the tab that announced, so it does not revalidate itself', () => {
    const otherTab = new CrossTabService();
    let selfNotifications = 0;
    otherTab.onChange(() => (selfNotifications += 1));

    otherTab.announce();

    expect(selfNotifications).toBe(0);
  });

  it('notifies the listener when another tab announces', () => {
    const otherTab = new CrossTabService();
    const listenerTab = new CrossTabService();
    let notifications = 0;
    listenerTab.onChange(() => (notifications += 1));

    otherTab.announce();
    expect(notifications).toBe(1);

    otherTab.announce();
    expect(notifications).toBe(2);
  });

  it('ignores messages that are not an announcement', () => {
    const listenerTab = new CrossTabService();
    let notifications = 0;
    listenerTab.onChange(() => (notifications += 1));

    new FakeBroadcastChannel(CHANNEL_NAME).postMessage({ type: 'unrelated', token: 'secret' });

    expect(notifications).toBe(0);
  });
});
