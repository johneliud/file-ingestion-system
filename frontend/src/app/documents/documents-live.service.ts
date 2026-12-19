import { DestroyRef, inject, Injectable, signal } from '@angular/core';
import { firstValueFrom } from 'rxjs';

import { environment } from '../../environments/environment';
import { AuthService } from '../auth/auth.service';
import { NotificationsService } from '../notifications/notifications.service';
import { DocumentsService } from './documents.service';
import { DocumentMetadata, isDocumentError, parseDocumentEvent } from './documents.models';
import { EventStreamFailure, StreamEvent, readEventStream } from './documents-events-stream';

/** Backend route of the authenticated document event stream; the version travels in the header. */
const EVENTS_PATH = '/documents/events';
const API_VERSION_HEADER = 'API-Version';
const API_VERSION_VALUE = '1';
/** First reconnect wait; every later failed attempt doubles it. */
const RECONNECT_BASE_DELAY_MS = 1000;
/** Bound of the reconnect wait, so a stream that never comes back cannot hammer the server. */
const RECONNECT_MAX_DELAY_MS = 30000;
/** Consecutive failed connection attempts after which the client falls back to bounded polling. */
const POLLING_FALLBACK_AFTER_FAILURES = 3;
/** Bounded cadence of the authoritative reads the fallback runs. */
const POLLING_INTERVAL_MS = 5000;

/** What the shared live update client is doing, so views can show it without owning the lifecycle. */
export type LiveUpdateStatus = 'idle' | 'connecting' | 'live' | 'polling';

export const LIVE_STATUS_LABELS: Readonly<Record<LiveUpdateStatus, string>> = {
  idle: '',
  connecting: 'Connecting to live updates',
  live: 'Live updates on',
  polling: 'Live updates unavailable. Refreshing every 5 seconds.',
};

export const LIVE_STATUS_DOT_CLASSES: Readonly<Record<LiveUpdateStatus, string>> = {
  idle: '',
  connecting: 'bg-warning',
  live: 'bg-success',
  polling: 'bg-warning',
};

type ProcessingOutcome = 'completed' | 'processing-failed' | 'upload-failed';

@Injectable({
  providedIn: 'root',
})
export class DocumentsLiveService {
  private readonly documents = inject(DocumentsService);
  private readonly auth = inject(AuthService);
  private readonly notifications = inject(NotificationsService);
  private readonly destroyRef = inject(DestroyRef);

  private readonly status = signal<LiveUpdateStatus>('idle');

  /** Connection state of the shared client; views render it, they never drive it. */
  readonly liveStatus = this.status.asReadonly();

  private running = false;
  private paused = false;
  private attempts = 0;
  private baselineRecorded = false;
  private controller: AbortController | null = null;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private pollTimer: ReturnType<typeof setInterval> | null = null;
  private readonly announced = new Map<string, ProcessingOutcome>();

  constructor() {
    this.releaseWhileHidden();
    this.destroyRef.onDestroy(() => this.stop());
  }

  /** Opens the stream for a signed in session; repeated calls never open a second connection. */
  start(): void {
    if (this.running) {
      return;
    }
    this.running = true;
    this.attempts = 0;
    void this.connect();
  }

  /** Releases the connection, the reconnect wait, and the fallback, leaving nothing in flight. */
  stop(): void {
    this.release();
    this.announced.clear();
    this.baselineRecorded = false;
  }

  /** Abandons the connection without forgetting what was already announced. */
  private release(): void {
    this.running = false;
    this.paused = false;
    this.attempts = 0;
    this.controller?.abort();
    this.controller = null;
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    this.stopPolling();
    this.status.set('idle');
  }

  private async connect(): Promise<void> {
    if (!this.running) {
      return;
    }
    const controller = new AbortController();
    this.controller = controller;
    this.status.set('connecting');

    try {
      await this.readStream(controller.signal);
      this.scheduleReconnect();
    } catch (error: unknown) {
      if (!this.running || controller.signal.aborted) {
        return;
      }
      if (needsSessionEnd(error)) {
        await this.endSession();
        return;
      }
      this.scheduleReconnect();
    }
  }

  private async readStream(signal: AbortSignal): Promise<void> {
    for await (const event of readEventStream(
      { url: `${environment.apiBaseUrl}${EVENTS_PATH}`, headers: this.headers(), signal },
      () => this.handleOpen(),
    )) {
      if (!this.running || signal.aborted) {
        return;
      }
      this.applyEvent(event);
    }
  }

  private async handleOpen(): Promise<void> {
    this.attempts = 0;
    this.stopPolling();
    this.status.set('live');
    await this.reconcile();
  }

  /** Reads the authoritative list, because a reconnect may have missed events. */
  private async reconcile(): Promise<void> {
    if (!this.running) {
      return;
    }
    try {
      await firstValueFrom(this.documents.refresh());
      this.reportChanges();
    } catch (error: unknown) {
      // A failed read keeps the last known state, and the events that follow still apply on top of it.
      if (needsSessionEnd(error)) {
        throw error;
      }
    }
  }

  /** The first authoritative read is the baseline, so only a later transition is announced. */
  private reportChanges(): void {
    if (!this.baselineRecorded) {
      this.baselineRecorded = true;
      for (const document of this.documents.documents()) {
        const outcome = processingOutcome(document);
        if (outcome !== null) {
          this.announced.set(document.id, outcome);
        }
      }
      return;
    }
    for (const document of this.documents.documents()) {
      const outcome = processingOutcome(document);
      if (outcome === null || this.announced.get(document.id) === outcome) {
        continue;
      }
      this.announced.set(document.id, outcome);
      this.announce(document, outcome);
    }
  }

  private applyEvent(event: StreamEvent): void {
    if (event.event !== 'document') {
      return;
    }
    const document = parseDocumentEvent(event.data);
    if (document === null) {
      return;
    }
    this.documents.applyDocument(document);
    this.reportChanges();
  }

  /** Announces a processing outcome once per document through the shared notification region. */
  private announce(document: DocumentMetadata, outcome: ProcessingOutcome): void {
    const filename = document.original_filename;
    switch (outcome) {
      case 'completed':
        this.notifications.success(`${filename} finished processing.`);
        break;
      case 'processing-failed':
        this.notifications.danger(`${filename} could not be processed.`);
        break;
      default:
        this.notifications.warning(`${filename} could not be uploaded.`);
        break;
    }
  }

  private scheduleReconnect(): void {
    if (!this.running) {
      return;
    }
    // The view keeps saying the client is reconnecting while it waits, because the stream is gone.
    this.status.set('connecting');
    this.attempts += 1;
    if (this.attempts >= POLLING_FALLBACK_AFTER_FAILURES) {
      this.startPolling();
    }
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      void this.connect();
    }, this.reconnectDelay());
  }

  private reconnectDelay(): number {
    return Math.min(RECONNECT_BASE_DELAY_MS * 2 ** (this.attempts - 1), RECONNECT_MAX_DELAY_MS);
  }

  private startPolling(): void {
    if (this.pollTimer === null) {
      this.pollTimer = setInterval(() => void this.pollOnce(), POLLING_INTERVAL_MS);
    }
    this.status.set('polling');
  }

  private stopPolling(): void {
    if (this.pollTimer === null) {
      return;
    }
    clearInterval(this.pollTimer);
    this.pollTimer = null;
  }

  private async pollOnce(): Promise<void> {
    try {
      await this.reconcile();
    } catch (error: unknown) {
      if (needsSessionEnd(error)) {
        await this.endSession();
      }
    }
  }

  /** The stream lost its session, so the shared session handling runs and the client stops. */
  private async endSession(): Promise<void> {
    this.stop();
    // A refused read already ran the shared session handling, and a revalidation still running
    // answers the same question, so neither is duplicated here.
    if (this.auth.currentUser() === null || this.auth.authStatus() === 'loading') {
      return;
    }
    await firstValueFrom(this.auth.revalidate());
  }

  /** A hidden tab has nothing to show, so the connection is released until the tab returns. */
  private releaseWhileHidden(): void {
    if (typeof document === 'undefined') {
      return;
    }
    const onVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        this.resume();
      } else {
        this.pause();
      }
    };
    document.addEventListener('visibilitychange', onVisibilityChange);
    this.destroyRef.onDestroy(() =>
      document.removeEventListener('visibilitychange', onVisibilityChange),
    );
  }

  /**
   * The announcements of the paused session stay remembered, so the read the return opens with
   * still reports what changed while the tab was hidden instead of absorbing it silently.
   */
  private pause(): void {
    if (!this.running) {
      return;
    }
    this.release();
    this.paused = true;
  }

  private resume(): void {
    if (!this.paused) {
      return;
    }
    this.paused = false;
    this.start();
  }

  private headers(): Record<string, string> {
    return { [API_VERSION_HEADER]: API_VERSION_VALUE };
  }
}

function processingOutcome(document: DocumentMetadata): ProcessingOutcome | null {
  if (document.processing_status === 'completed') {
    return 'completed';
  }
  if (document.processing_status === 'failed') {
    return 'processing-failed';
  }
  if (document.upload_status === 'failed') {
    return 'upload-failed';
  }
  return null;
}

/** A refused stream and a refused read both mean the session is over. */
function needsSessionEnd(error: unknown): boolean {
  if (isDocumentError(error)) {
    return error.kind === 'session-expired';
  }
  return error instanceof EventStreamFailure && error.status === 401;
}
