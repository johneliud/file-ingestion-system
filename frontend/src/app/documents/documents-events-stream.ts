export interface StreamEvent {
  readonly event: string;
  readonly data: string;
}

export interface EventStreamRequest {
  readonly url: string;
  readonly headers: Readonly<Record<string, string>>;
  readonly signal?: AbortSignal;
}

export class EventStreamFailure extends Error {
  readonly status: number;

  constructor(status: number) {
    super(`the event stream answered HTTP ${status}`);
    this.name = 'EventStreamFailure';
    this.status = status;
  }
}

/**
 * Streams the authenticated event response with fetch, because EventSource cannot send the
 * API version header; `onOpen` runs before the first event is yielded, so the authoritative
 * baseline is read first.
 */
export async function* readEventStream(
  request: EventStreamRequest,
  onOpen: () => Promise<void> | void,
): AsyncGenerator<StreamEvent> {
  const response = await fetch(request.url, {
    method: 'GET',
    headers: { Accept: 'text/event-stream', ...request.headers },
    credentials: 'include',
    cache: 'no-store',
    signal: request.signal,
  });

  if (!response.ok || response.body === null) {
    throw new EventStreamFailure(response.status);
  }

  await onOpen();

  if (request.signal?.aborted === true) {
    return;
  }

  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  const parser = new SseParser();

  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) {
        return;
      }
      for (const event of parser.push(decoder.decode(value, { stream: true }))) {
        yield event;
      }
    }
  } finally {
    await reader.cancel().catch(() => undefined);
  }
}

export class SseParser {
  private buffer = '';
  private eventName = '';
  private dataLines: string[] = [];

  push(chunk: string): readonly StreamEvent[] {
    this.buffer += chunk;
    const events: StreamEvent[] = [];

    for (;;) {
      const line = this.takeLine();
      if (line === null) {
        return events;
      }
      const event = this.consumeLine(line);
      if (event !== null) {
        events.push(event);
      }
    }
  }

  private takeLine(): string | null {
    for (let index = 0; index < this.buffer.length; index += 1) {
      const terminator = terminatorLength(this.buffer, index);
      if (terminator === 0) {
        continue;
      }
      const line = this.buffer.slice(0, index);
      this.buffer = this.buffer.slice(index + terminator);
      return line;
    }
    return null;
  }

  private consumeLine(line: string): StreamEvent | null {
    if (line === '') {
      return this.dispatch();
    }
    if (line.startsWith(':')) {
      return null;
    }

    const separator = line.indexOf(':');
    const field = separator === -1 ? line : line.slice(0, separator);
    const raw = separator === -1 ? '' : line.slice(separator + 1);
    const value = raw.startsWith(' ') ? raw.slice(1) : raw;

    switch (field) {
      case 'event':
        this.eventName = value;
        break;
      case 'data':
        this.dataLines.push(value);
        break;
      default:
        break;
    }
    return null;
  }

  private dispatch(): StreamEvent | null {
    if (this.dataLines.length === 0) {
      this.eventName = '';
      return null;
    }
    const event: StreamEvent = {
      event: this.eventName === '' ? 'message' : this.eventName,
      data: this.dataLines.join('\n'),
    };
    this.eventName = '';
    this.dataLines = [];
    return event;
  }
}

function terminatorLength(text: string, index: number): number {
  if (text[index] === '\n') {
    return 1;
  }
  if (text[index] !== '\r') {
    return 0;
  }
  if (index + 1 >= text.length) {
    return 0;
  }
  return text[index + 1] === '\n' ? 2 : 1;
}
