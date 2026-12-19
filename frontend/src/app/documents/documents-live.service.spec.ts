import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { firstValueFrom } from 'rxjs';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { NotificationsService } from '../notifications/notifications.service';
import { DocumentsService } from './documents.service';
import { DocumentMetadata } from './documents.models';
import { DocumentsLiveService } from './documents-live.service';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';

const ID = 'f37f7a5f-33f3-4e91-a59b-e5a41b0f84a5';

const PENDING: DocumentMetadata = {
  id: ID,
  original_filename: 'report.pdf',
  mime_type: 'application/pdf',
  file_extension: '.pdf',
  file_size_bytes: 128 * 1024,
  sha256: 'a'.repeat(64),
  upload_status: 'uploaded',
  processing_status: 'pending',
  processing_error: null,
  deletion_status: 'active',
  completed_at: null,
  created_at: '2026-12-17T10:00:00Z',
  updated_at: '2026-12-17T10:00:00Z',
};

const EXTRACTING: DocumentMetadata = {
  ...PENDING,
  processing_status: 'extracting',
  updated_at: '2026-12-17T10:01:00Z',
};

const COMPLETED: DocumentMetadata = {
  ...PENDING,
  processing_status: 'completed',
  completed_at: '2026-12-17T10:05:00Z',
  updated_at: '2026-12-17T10:05:00Z',
};

/** One stream attempt the test feeds by hand; nothing real is connected. */
interface StreamAttempt {
  readonly signal: AbortSignal;
  push(chunk: string): void;
  close(): void;
}

interface FetchDouble {
  readonly attempts: readonly StreamAttempt[];
  /** Every connection the client attempted, including the ones that never opened. */
  connections(): number;
  /** Makes every later attempt fail the way an unreachable server does. */
  breakConnection(): void;
  /** Lets the client connect again, the way a server that came back does. */
  restoreConnection(): void;
}

function sseEvent(document: DocumentMetadata): string {
  return `event: document\ndata: ${JSON.stringify(document)}\n\n`;
}

function installFetch(): FetchDouble {
  const attempts: StreamAttempt[] = [];
  let callCount = 0;
  let broken = false;

  const openStream = (_url: string, init: RequestInit & { signal: AbortSignal }) => {
    let controller!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({
      start(streamController) {
        controller = streamController;
      },
    });
    attempts.push({
      signal: init.signal,
      push(chunk: string) {
        controller.enqueue(new TextEncoder().encode(chunk));
      },
      close() {
        controller.close();
      },
    });
    // A real request stops answering once its signal aborts, so the double behaves the same way.
    init.signal.addEventListener('abort', () => {
      controller.error(new DOMException('The stream was aborted.', 'AbortError'));
    });
    return Promise.resolve(
      new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }),
    );
  };

  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init: RequestInit & { signal: AbortSignal }) => {
      callCount += 1;
      return broken
        ? Promise.reject(new TypeError('Cannot reach the server'))
        : openStream(url, init);
    }),
  );

  return {
    attempts,
    connections: () => callCount,
    breakConnection() {
      broken = true;
    },
    restoreConnection() {
      broken = false;
    },
  };
}

/** Drains the microtasks the stream and the reconcile chain run on. */
async function settle(): Promise<void> {
  await vi.advanceTimersByTimeAsync(0);
  for (let turn = 0; turn < 10; turn += 1) {
    await Promise.resolve();
  }
}

async function advance(milliseconds: number): Promise<void> {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await settle();
}

describe('DocumentsLiveService', () => {
  let service: DocumentsLiveService;
  let documents: DocumentsService;
  let auth: AuthService;
  let notifications: NotificationsService;
  let httpMock: HttpTestingController;
  let fetchDouble: FetchDouble;

  beforeEach(async () => {
    installFakeBroadcastChannel();
    vi.useFakeTimers();
    fetchDouble = installFetch();

    await TestBed.configureTestingModule({
      providers: [provideHttpClientTesting()],
    }).compileComponents();
    service = TestBed.inject(DocumentsLiveService);
    documents = TestBed.inject(DocumentsService);
    auth = TestBed.inject(AuthService);
    notifications = TestBed.inject(NotificationsService);
    httpMock = TestBed.inject(HttpTestingController);
  });

  afterEach(() => {
    service.stop();
    for (const notification of notifications.notifications()) {
      notifications.dismiss(notification.id);
    }
    Reflect.deleteProperty(document, 'visibilityState');
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  async function establishSession(): Promise<void> {
    const revalidation = firstValueFrom(auth.revalidate());
    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;
  }

  /** Starts the client and settles the authoritative read the connection opens with. */
  async function startWithList(list: readonly DocumentMetadata[]): Promise<void> {
    service.start();
    await settle();
    httpMock.expectOne('/documents').flush({ documents: list });
    await settle();
  }

  async function reconcileWith(list: readonly DocumentMetadata[]): Promise<void> {
    httpMock.expectOne('/documents').flush({ documents: list });
    await settle();
  }

  /** Answers every authoritative read the fallback and the reconnects issued. */
  async function flushPendingReads(list: readonly DocumentMetadata[] = [PENDING]): Promise<void> {
    for (const request of httpMock.match('/documents')) {
      request.flush({ documents: list });
    }
    await settle();
  }

  function setVisibility(state: 'visible' | 'hidden'): void {
    Object.defineProperty(document, 'visibilityState', { value: state, configurable: true });
    document.dispatchEvent(new Event('visibilitychange'));
  }

  it('opens the stream with the version header, the cookies, and the authoritative list', async () => {
    await establishSession();
    service.start();
    service.start();
    await settle();

    const attempt = fetchDouble.attempts[0];
    expect(attempt).toBeDefined();
    expect(fetchDouble.attempts).toHaveLength(1);
    // The authoritative read is still in flight, so nothing is applied before it answers.
    expect(documents.documents()).toEqual([]);
    expect(service.liveStatus()).toBe('live');

    await reconcileWith([PENDING]);

    expect(documents.documents()).toEqual([PENDING]);
  });

  it('applies a document event on top of the authoritative list', async () => {
    await establishSession();
    await startWithList([PENDING]);

    fetchDouble.attempts[0].push(sseEvent(EXTRACTING));
    await settle();

    expect(documents.documents()).toEqual([EXTRACTING]);
  });

  it('adds a document the authoritative list did not hold', async () => {
    await establishSession();
    await startWithList([]);

    fetchDouble.attempts[0].push(sseEvent(PENDING));
    await settle();

    expect(documents.documents()).toEqual([PENDING]);
  });

  it('ignores an event older than the state already held', async () => {
    await establishSession();
    await startWithList([EXTRACTING]);

    fetchDouble.attempts[0].push(sseEvent(PENDING));
    await settle();

    expect(documents.documents()).toEqual([EXTRACTING]);
  });

  it('keeps the list unchanged when an event cannot be read', async () => {
    await establishSession();
    await startWithList([PENDING]);

    fetchDouble.attempts[0].push('event: document\ndata: not json\n\n');
    await settle();

    expect(documents.documents()).toEqual([PENDING]);
  });

  it('ignores events that name another event type', async () => {
    await establishSession();
    await startWithList([PENDING]);

    fetchDouble.attempts[0].push(`event: unknown\ndata: ${JSON.stringify(EXTRACTING)}\n\n`);
    await settle();

    expect(documents.documents()).toEqual([PENDING]);
  });

  it('announces a processing outcome once through the notification region', async () => {
    await establishSession();
    await startWithList([PENDING]);
    expect(notifications.notifications()).toHaveLength(0);

    fetchDouble.attempts[0].push(sseEvent(COMPLETED));
    await settle();
    expect(notifications.notifications().map((notification) => notification.message)).toEqual([
      'report.pdf finished processing.',
    ]);

    fetchDouble.attempts[0].push(sseEvent(COMPLETED));
    fetchDouble.attempts[0].push(sseEvent(PENDING));
    await settle();
    expect(notifications.notifications()).toHaveLength(1);
  });

  it('reconnects with a bounded wait and reconciles the authoritative state again', async () => {
    await establishSession();
    await startWithList([PENDING]);

    fetchDouble.attempts[0].close();
    await settle();
    expect(service.liveStatus()).toBe('connecting');

    await advance(999);
    expect(fetchDouble.attempts).toHaveLength(1);

    await advance(1);
    expect(fetchDouble.attempts).toHaveLength(2);
    await reconcileWith([COMPLETED]);

    expect(documents.documents()).toEqual([COMPLETED]);
    expect(service.liveStatus()).toBe('live');
  });

  it('doubles the wait between failed attempts up to the bound', async () => {
    await establishSession();
    await startWithList([PENDING]);
    fetchDouble.breakConnection();
    fetchDouble.attempts[0].close();
    await settle();

    await advance(999);
    expect(fetchDouble.connections()).toBe(1);
    await advance(1);
    expect(fetchDouble.connections()).toBe(2);

    await advance(1999);
    expect(fetchDouble.connections()).toBe(2);
    await advance(1);
    expect(fetchDouble.connections()).toBe(3);

    await advance(3999);
    expect(fetchDouble.connections()).toBe(3);
    await advance(1);
    expect(fetchDouble.connections()).toBe(4);

    await advance(7999);
    expect(fetchDouble.connections()).toBe(4);
    await advance(1);
    expect(fetchDouble.connections()).toBe(5);

    await advance(15999);
    expect(fetchDouble.connections()).toBe(5);
    await advance(1);
    expect(fetchDouble.connections()).toBe(6);

    // The wait keeps growing, but never past the bound.
    await advance(29999);
    expect(fetchDouble.connections()).toBe(6);
    await advance(1);
    expect(fetchDouble.connections()).toBe(7);
  });

  it('falls back to bounded polling after repeated connection failures', async () => {
    await establishSession();
    await startWithList([PENDING]);
    fetchDouble.breakConnection();
    fetchDouble.attempts[0].close();
    await settle();

    await advance(7000);
    expect(fetchDouble.connections()).toBe(4);
    expect(service.liveStatus()).toBe('polling');

    // The fallback reads authoritative state on a bounded cadence instead of hammering the server.
    await advance(4999);
    await flushPendingReads();
    expect(documents.documents()).toEqual([PENDING]);

    await advance(5001);
    await flushPendingReads([COMPLETED]);
    expect(documents.documents()).toEqual([COMPLETED]);
    expect(service.liveStatus()).toBe('polling');
    expect(notifications.notifications().map((notification) => notification.message)).toEqual([
      'report.pdf finished processing.',
    ]);
  });

  it('returns to the stream when it becomes available again', async () => {
    await establishSession();
    await startWithList([PENDING]);
    fetchDouble.breakConnection();
    fetchDouble.attempts[0].close();
    await settle();
    await advance(7000);
    expect(service.liveStatus()).toBe('polling');

    fetchDouble.restoreConnection();
    await advance(8000);
    await flushPendingReads([EXTRACTING]);
    expect(fetchDouble.connections()).toBe(5);
    expect(documents.documents()).toEqual([EXTRACTING]);
    expect(service.liveStatus()).toBe('live');

    await advance(20000);
    await flushPendingReads();
    expect(fetchDouble.connections()).toBe(5);
    expect(documents.documents()).toEqual([EXTRACTING]);
    expect(documents.documents()).toEqual([EXTRACTING]);
    expect(service.liveStatus()).toBe('live');

    await advance(20000);
    await flushPendingReads();
    expect(fetchDouble.connections()).toBe(5);
    expect(documents.documents()).toEqual([EXTRACTING]);
  });

  it('ends the session when the stream is refused', async () => {
    await establishSession();
    const refused = new Response('', { status: 401, statusText: 'Unauthorized' });
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.resolve(refused)),
    );

    service.start();
    await settle();

    const revalidations = httpMock.match('/auth/users/me');
    expect(revalidations).toHaveLength(1);
    revalidations[0].flush({ error: 'authentication required' }, { status: 401, statusText: '' });
    await settle();

    expect(auth.currentUser()).toBeNull();
    expect(auth.error()?.kind).toBe('session-expired');
    expect(service.liveStatus()).toBe('idle');
    expect(httpMock.match('/documents')).toHaveLength(0);
    expect(httpMock.match('/auth/users/me')).toHaveLength(0);
  });

  it('ends the session when the authoritative read reports expiry', async () => {
    await establishSession();
    service.start();
    await settle();

    httpMock
      .expectOne('/documents')
      .flush({ error: 'authentication required' }, { status: 401, statusText: '' });
    httpMock
      .expectOne('/auth/users/me')
      .flush({ error: 'authentication required' }, { status: 401, statusText: '' });
    await settle();

    expect(auth.currentUser()).toBeNull();
    expect(service.liveStatus()).toBe('idle');
    expect(httpMock.match('/documents')).toHaveLength(0);
    expect(httpMock.match('/auth/users/me')).toHaveLength(0);
  });

  it('aborts the stream and drops every timer when it stops', async () => {
    await establishSession();
    await startWithList([PENDING]);
    const signal = fetchDouble.attempts[0].signal;

    service.stop();
    await settle();

    expect(signal.aborted).toBe(true);
    expect(service.liveStatus()).toBe('idle');

    await advance(120000);
    expect(fetchDouble.attempts).toHaveLength(1);
    expect(httpMock.match('/documents')).toHaveLength(0);
  });

  it('releases the stream while the document is hidden and reconnects when it returns', async () => {
    await establishSession();
    await startWithList([PENDING]);

    setVisibility('hidden');
    await settle();

    expect(fetchDouble.attempts[0].signal.aborted).toBe(true);
    expect(service.liveStatus()).toBe('idle');
    await advance(30000);
    expect(fetchDouble.attempts).toHaveLength(1);

    setVisibility('visible');
    await settle();
    expect(fetchDouble.attempts).toHaveLength(2);
    await reconcileWith([EXTRACTING]);

    expect(documents.documents()).toEqual([EXTRACTING]);
    expect(service.liveStatus()).toBe('live');
  });

  it('announces what completed while the tab was hidden once it returns', async () => {
    await establishSession();
    await startWithList([PENDING]);

    setVisibility('hidden');
    await settle();
    setVisibility('visible');
    await settle();
    await reconcileWith([COMPLETED]);

    expect(notifications.notifications().map((notification) => notification.message)).toEqual([
      'report.pdf finished processing.',
    ]);
  });
});
