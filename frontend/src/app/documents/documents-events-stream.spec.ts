import {
  EventStreamFailure,
  SseParser,
  StreamEvent,
  readEventStream,
} from './documents-events-stream';

/** A response body the test feeds by hand, so no real network or timer is involved. */
interface ControlledStream {
  readonly response: Response;
  push(chunk: string): void;
  close(): void;
}

function controlledStream(): ControlledStream {
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  const body = new ReadableStream<Uint8Array>({
    start(streamController) {
      controller = streamController;
    },
  });
  return {
    response: new Response(body, {
      status: 200,
      headers: { 'Content-Type': 'text/event-stream' },
    }),
    push(chunk: string) {
      controller.enqueue(new TextEncoder().encode(chunk));
    },
    close() {
      controller.close();
    },
  };
}

/** Gives the reader loop a turn without depending on wall clock time. */
async function settle(): Promise<void> {
  await new Promise<void>((resolve) => setTimeout(resolve, 0));
}

async function readAll(events: AsyncGenerator<StreamEvent>): Promise<readonly StreamEvent[]> {
  const collected: StreamEvent[] = [];
  for await (const event of events) {
    collected.push(event);
  }
  return collected;
}

describe('SseParser', () => {
  function parse(...chunks: string[]): readonly StreamEvent[] {
    const parser = new SseParser();
    return chunks.flatMap((chunk) => [...parser.push(chunk)]);
  }

  it('reads the event name and the data of one block', () => {
    expect(parse('event: document\ndata: {"id":"a"}\n\n')).toEqual([
      { event: 'document', data: '{"id":"a"}' },
    ]);
  });

  it('joins multi-line data with a newline', () => {
    expect(parse('event: document\ndata: {"id":\ndata: "a"}\n\n')).toEqual([
      { event: 'document', data: '{"id":\n"a"}' },
    ]);
  });

  it('strips a single space after the field colon and keeps the rest', () => {
    expect(parse('event:  document\ndata:  padded\n\n')).toEqual([
      { event: ' document', data: ' padded' },
    ]);
  });

  it('dispatches on the blank line and keeps an incomplete block buffered', () => {
    const parser = new SseParser();
    expect(parser.push('event: document\ndata: one\n')).toEqual([]);
    expect(parser.push('\n')).toEqual([{ event: 'document', data: 'one' }]);
    expect(parser.push('event: document\ndata: two\n')).toEqual([]);
  });

  it('ignores heartbeat comments and blocks without data', () => {
    expect(parse(': heartbeat\n\n', 'event: document\n\n', ': keep alive\n\n')).toEqual([]);
  });

  it('reads a field line that carries no colon', () => {
    expect(parse('data\ndata: value\n\n')).toEqual([{ event: 'message', data: '\nvalue' }]);
  });

  it('accepts CRLF and lone CR terminators split across chunks', () => {
    expect(parse('event: document\r', '\ndata: {"id":"a"}\r\n\r', '\n')).toEqual([
      { event: 'document', data: '{"id":"a"}' },
    ]);
  });

  it('reads several events delivered in one chunk', () => {
    expect(parse('data: one\n\ndata: two\n\n')).toEqual([
      { event: 'message', data: 'one' },
      { event: 'message', data: 'two' },
    ]);
  });

  it('ignores unknown fields', () => {
    expect(parse('id: 7\nretry: 5000\ndata: value\n\n')).toEqual([
      { event: 'message', data: 'value' },
    ]);
  });
});

describe('readEventStream', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('sends the version header, the session cookies, and an event-stream accept header', async () => {
    const stream = controlledStream();
    stream.push('event: document\ndata: {"id":"a"}\n\n');
    stream.close();
    const fetchMock = vi.fn(() => Promise.resolve(stream.response));
    vi.stubGlobal('fetch', fetchMock);

    const events = await readAll(
      readEventStream(
        { url: '/documents/events', headers: { 'API-Version': '1' } },
        () => undefined,
      ),
    );

    expect(events).toEqual([{ event: 'document', data: '{"id":"a"}' }]);
    expect(fetchMock).toHaveBeenCalledWith(
      '/documents/events',
      expect.objectContaining({
        method: 'GET',
        headers: { Accept: 'text/event-stream', 'API-Version': '1' },
        credentials: 'include',
      }),
    );
  });

  it('reads the baseline before it yields the first event', async () => {
    const stream = controlledStream();
    stream.push('event: document\ndata: {"id":"a"}\n\n');
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.resolve(stream.response)),
    );
    const opened: string[] = [];

    const events = readEventStream({ url: '/documents/events', headers: {} }, () => {
      opened.push('open');
    });
    const first = events.next();
    await settle();

    expect(opened).toEqual(['open']);
    expect((await first).value).toEqual({ event: 'document', data: '{"id":"a"}' });

    stream.close();
    expect(await events.next()).toEqual({ done: true, value: undefined });
  });

  it('reports the status when the stream cannot be opened', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.resolve(new Response('', { status: 401 }))),
    );

    await expect(
      readAll(readEventStream({ url: '/documents/events', headers: {} }, () => undefined)),
    ).rejects.toBeInstanceOf(EventStreamFailure);
  });

  it('reports a response that carries no body as a failure', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.resolve(new Response(null, { status: 204 }))),
    );

    await expect(
      readAll(readEventStream({ url: '/documents/events', headers: {} }, () => undefined)),
    ).rejects.toMatchObject({ status: 204 });
  });

  it('reads a heartbeat and an event that arrive in separate chunks', async () => {
    const stream = controlledStream();
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.resolve(stream.response)),
    );

    const reading = readAll(
      readEventStream({ url: '/documents/events', headers: {} }, () => undefined),
    );
    stream.push(': heartbeat\n\n');
    await settle();
    stream.push('event: document\ndata: {"id":');
    await settle();
    stream.push('"b"}\n\n');
    await settle();
    stream.close();

    expect(await reading).toEqual([{ event: 'document', data: '{"id":"b"}' }]);
  });
});
