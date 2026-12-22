import { HttpClient, HttpErrorResponse, HttpEvent, HttpHeaders } from '@angular/common/http';
import { Injectable, inject, signal } from '@angular/core';
import { Observable, catchError, map, switchMap, tap, throwError } from 'rxjs';

import { environment } from '../../environments/environment';
import { MESSAGES } from '../auth/auth.models';
import { AuthService } from '../auth/auth.service';
import {
  DOCUMENT_MESSAGES,
  DocumentError,
  DocumentListResponse,
  DocumentMetadata,
  SummaryDownload,
  SummaryResponse,
  isNewerDocument,
} from './documents.models';

const DOCUMENTS_URL = '/documents';
const API_VERSION_HEADER = 'API-Version';
const API_VERSION_VALUE = '1';
const CSRF_TOKEN_HEADER = 'X-CSRF-Token';

@Injectable({
  providedIn: 'root',
})
export class DocumentsService {
  private readonly http = inject(HttpClient);
  private readonly auth = inject(AuthService);
  private readonly items = signal<readonly DocumentMetadata[]>([]);

  readonly documents = this.items.asReadonly();

  refresh(): Observable<readonly DocumentMetadata[]> {
    return this.http
      .get<DocumentListResponse>(this.requestUrl(), {
        headers: this.headers(),
        withCredentials: true,
      })
      .pipe(
        map((response) => response.documents),
        tap((documents) => this.items.set(documents)),
        catchError((error: unknown) => this.handleFailure(error, describeDocumentFailure)),
      );
  }

  /** Applies one streamed event; it only wins while it is newer than the state already held. */
  applyDocument(document: DocumentMetadata): void {
    this.items.update((current) => mergeDocument(current, document));
  }

  upload(file: File): Observable<HttpEvent<DocumentMetadata>> {
    const body = new FormData();
    body.append('file', file);

    return this.auth
      .withCsrf((token) =>
        this.http.post<DocumentMetadata>(this.requestUrl(), body, {
          headers: this.headers(token),
          withCredentials: true,
          reportProgress: true,
          observe: 'events',
        }),
      )
      .pipe(catchError((error: unknown) => this.handleFailure(error, describeDocumentFailure)));
  }

  getDocument(id: string): Observable<DocumentMetadata> {
    return this.http
      .get<DocumentMetadata>(this.documentUrl(id), {
        headers: this.headers(),
        withCredentials: true,
      })
      .pipe(catchError((error: unknown) => this.handleFailure(error, describeDocumentReadFailure)));
  }

  deleteDocument(id: string): Observable<void> {
    return this.auth
      .withCsrf((token) =>
        this.http.delete(this.documentUrl(id), {
          headers: this.headers(token),
          withCredentials: true,
          observe: 'response',
        }),
      )
      .pipe(
        map((response) => {
          if (response.status !== 202) {
            throw { kind: 'contract', message: DOCUMENT_MESSAGES.unreadableResponse };
          }
          return undefined;
        }),
        catchError((error: unknown) => this.handleFailure(error, describeDocumentDeleteFailure)),
      );
  }

  getSummary(id: string): Observable<SummaryResponse> {
    return this.http
      .get<SummaryResponse>(this.summaryUrl(id), {
        headers: this.headers(),
        withCredentials: true,
      })
      .pipe(catchError((error: unknown) => this.handleFailure(error, describeSummaryReadFailure)));
  }

  downloadSummary(id: string): Observable<SummaryDownload> {
    return this.http
      .get(`${this.summaryUrl(id)}/download`, {
        headers: this.headers(),
        withCredentials: true,
        responseType: 'blob',
        observe: 'response',
      })
      .pipe(
        map((response) => ({
          blob: response.body ?? new Blob(),
          filename: downloadFilename(response.headers.get('Content-Disposition')),
        })),
        catchError((error: unknown) => this.handleFailure(error, describeSummaryReadFailure)),
      );
  }

  private handleFailure(
    error: unknown,
    describe: (error: unknown) => DocumentError,
  ): Observable<never> {
    if (error instanceof HttpErrorResponse && error.status === 401) {
      return this.auth
        .revalidate()
        .pipe(
          switchMap(() =>
            throwError(() => ({ kind: 'session-expired', message: MESSAGES.sessionExpired })),
          ),
        );
    }
    return throwError(() => describe(error));
  }

  private documentUrl(id: string): string {
    return `${this.requestUrl()}/${id}`;
  }

  private summaryUrl(id: string): string {
    return `${this.documentUrl(id)}/summary`;
  }

  private requestUrl(): string {
    return `${environment.apiBaseUrl}${DOCUMENTS_URL}`;
  }

  private headers(token: string | null = null): HttpHeaders {
    const headers = new HttpHeaders().set(API_VERSION_HEADER, API_VERSION_VALUE);
    return token === null ? headers : headers.set(CSRF_TOKEN_HEADER, token);
  }
}

function describeDocumentFailure(error: unknown): DocumentError {
  if (!(error instanceof HttpErrorResponse)) {
    return { kind: 'contract', message: DOCUMENT_MESSAGES.unreadableResponse };
  }

  switch (error.status) {
    case 0:
      return { kind: 'network', message: DOCUMENT_MESSAGES.network };
    case 400:
      return { kind: 'request', message: DOCUMENT_MESSAGES.request };
    case 403:
      return { kind: 'forbidden', message: DOCUMENT_MESSAGES.forbidden };
    case 413:
      return { kind: 'too-large', message: DOCUMENT_MESSAGES.tooLarge };
    case 415:
      return { kind: 'unsupported', message: DOCUMENT_MESSAGES.unsupported };
    case 422:
      return { kind: 'invalid-content', message: DOCUMENT_MESSAGES.invalidContent };
    case 500:
      return { kind: 'server', message: DOCUMENT_MESSAGES.server };
    default:
      return { kind: 'server', message: DOCUMENT_MESSAGES.server };
  }
}

function describeDocumentReadFailure(error: unknown): DocumentError {
  if (!(error instanceof HttpErrorResponse)) {
    return { kind: 'contract', message: DOCUMENT_MESSAGES.unreadableResponse };
  }

  switch (error.status) {
    case 0:
      return { kind: 'network', message: DOCUMENT_MESSAGES.network };
    case 404:
      return { kind: 'not-found', message: DOCUMENT_MESSAGES.notFound };
    default:
      return { kind: 'server', message: DOCUMENT_MESSAGES.server };
  }
}

function describeDocumentDeleteFailure(error: unknown): DocumentError {
  if (!(error instanceof HttpErrorResponse)) {
    return { kind: 'contract', message: DOCUMENT_MESSAGES.unreadableResponse };
  }

  switch (error.status) {
    case 0:
      return { kind: 'network', message: DOCUMENT_MESSAGES.network };
    case 403:
      return { kind: 'forbidden', message: DOCUMENT_MESSAGES.forbidden };
    case 404:
      return { kind: 'not-found', message: DOCUMENT_MESSAGES.notFound };
    case 409:
      return { kind: 'request', message: DOCUMENT_MESSAGES.deleteUploadInProgress };
    default:
      return { kind: 'server', message: DOCUMENT_MESSAGES.server };
  }
}

function describeSummaryReadFailure(error: unknown): DocumentError {
  if (!(error instanceof HttpErrorResponse)) {
    return { kind: 'contract', message: DOCUMENT_MESSAGES.unreadableResponse };
  }

  switch (error.status) {
    case 0:
      return { kind: 'network', message: DOCUMENT_MESSAGES.network };
    case 404:
    case 403:
      return { kind: 'summary-not-found', message: DOCUMENT_MESSAGES.summaryNotFound };
    default:
      return { kind: 'server', message: DOCUMENT_MESSAGES.server };
  }
}

function downloadFilename(disposition: string | null): string {
  const match = disposition === null ? null : /filename="([^"]+)"/i.exec(disposition);
  return match?.[1] ?? 'summary.txt';
}

function mergeDocument(
  current: readonly DocumentMetadata[],
  document: DocumentMetadata,
): readonly DocumentMetadata[] {
  const index = current.findIndex((entry) => entry.id === document.id);
  if (index === -1) {
    return [document, ...current];
  }
  if (!isNewerDocument(document, current[index])) {
    return current;
  }
  const merged = [...current];
  merged[index] = document;
  return merged;
}
