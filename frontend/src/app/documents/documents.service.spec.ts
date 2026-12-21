import { HttpHeaders, HttpResponse } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { firstValueFrom, lastValueFrom } from 'rxjs';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { DOCUMENT_MESSAGES, DocumentMetadata, SummaryResponse } from './documents.models';
import { DocumentsService } from './documents.service';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';
const STALE_TOKEN = 'token-the-server-already-replaced';
const FRESH_TOKEN = 'token-the-server-just-issued';
const DOCUMENT: DocumentMetadata = {
  id: 'f37f7a5f-33f3-4e91-a59b-e5a41b0f84a5',
  original_filename: 'report.pdf',
  mime_type: 'application/pdf',
  file_extension: '.pdf',
  file_size_bytes: 128,
  sha256: 'a'.repeat(64),
  upload_status: 'uploaded',
  processing_status: 'pending',
  processing_error: null,
  deletion_status: 'active',
  completed_at: null,
  created_at: '2026-12-17T10:00:00Z',
  updated_at: '2026-12-17T10:00:00Z',
};

function pdfFile(): File {
  return new File(['%PDF-1.7\n%%EOF\n'], 'report.pdf', { type: 'application/pdf' });
}

const SUMMARY: SummaryResponse = {
  document_id: DOCUMENT.id,
  summary: {
    overview: 'The document reports revenue for two quarters.',
    key_points: ['Quarter one revenue', 'Quarter two revenue'],
    important_findings: ['Quarter two grew'],
    conclusions: ['Revenue is recorded per quarter.'],
    notable_details: [],
  },
  created_at: '2026-12-17T12:00:00Z',
  updated_at: '2026-12-17T12:01:00Z',
};

describe('DocumentsService', () => {
  let service: DocumentsService;
  let auth: AuthService;
  let httpMock: HttpTestingController;

  beforeEach(() => {
    installFakeBroadcastChannel();
    TestBed.configureTestingModule({ providers: [provideHttpClientTesting()] });
    service = TestBed.inject(DocumentsService);
    auth = TestBed.inject(AuthService);
    httpMock = TestBed.inject(HttpTestingController);
  });

  afterEach(() => {
    httpMock.verify();
    vi.unstubAllGlobals();
  });

  async function establishSession(token = TOKEN): Promise<void> {
    const revalidation = firstValueFrom(auth.revalidate());
    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: token });
    await revalidation;
  }

  it('lists documents with the API version and session cookies', async () => {
    await establishSession();
    const refreshed = firstValueFrom(service.refresh());

    const request = httpMock.expectOne('/documents');
    expect(request.request.method).toBe('GET');
    expect(request.request.headers.get('API-Version')).toBe('1');
    expect(request.request.headers.get('X-CSRF-Token')).toBeNull();
    expect(request.request.withCredentials).toBe(true);
    request.flush({ documents: [DOCUMENT] });

    await expect(refreshed).resolves.toEqual([DOCUMENT]);
    expect(service.documents()).toEqual([DOCUMENT]);
  });

  it('uploads one multipart file with version, credentials, CSRF, and progress enabled', async () => {
    await establishSession();
    const file = pdfFile();
    const uploaded = lastValueFrom(service.upload(file));

    const request = httpMock.expectOne('/documents');
    expect(request.request.method).toBe('POST');
    expect(request.request.headers.get('API-Version')).toBe('1');
    expect(request.request.headers.get('X-CSRF-Token')).toBe(TOKEN);
    expect(request.request.withCredentials).toBe(true);
    expect(request.request.reportProgress).toBe(true);
    expect(request.request.body).toBeInstanceOf(FormData);
    expect((request.request.body as FormData).get('file')).toEqual(file);
    request.flush(DOCUMENT, { status: 201, statusText: 'Created' });

    const response = await uploaded;
    if (!(response instanceof HttpResponse)) {
      throw new Error('upload did not end with an HTTP response');
    }
    expect(response.body).toEqual(DOCUMENT);
  });

  it('refreshes a rejected CSRF token and retries the upload once', async () => {
    await establishSession(STALE_TOKEN);
    const uploaded = lastValueFrom(service.upload(pdfFile()));

    const rejected = httpMock.expectOne('/documents');
    expect(rejected.request.headers.get('X-CSRF-Token')).toBe(STALE_TOKEN);
    rejected.flush({ error: 'request rejected' }, { status: 403, statusText: '' });

    httpMock.expectOne('/auth/csrf').flush({ csrf_token: FRESH_TOKEN });
    const retried = httpMock.expectOne('/documents');
    expect(retried.request.headers.get('X-CSRF-Token')).toBe(FRESH_TOKEN);
    retried.flush(DOCUMENT, { status: 201, statusText: 'Created' });

    await expect(uploaded).resolves.toMatchObject({ body: DOCUMENT });
    httpMock.expectNone('/auth/csrf');
  });

  it('expires the known session on a 401 instead of returning a generic failure', async () => {
    await establishSession();
    const uploaded = lastValueFrom(service.upload(pdfFile()));

    httpMock
      .expectOne('/documents')
      .flush({ error: 'authentication required' }, { status: 401, statusText: '' });
    httpMock
      .expectOne('/auth/users/me')
      .flush({ error: 'authentication required' }, { status: 401, statusText: '' });

    await expect(uploaded).rejects.toEqual({
      kind: 'session-expired',
      message: 'Your session has expired. Please sign in again.',
    });
    expect(auth.currentUser()).toBeNull();
    expect(auth.error()?.kind).toBe('session-expired');
  });

  it.each([
    [400, 'request', 'The upload request was invalid. Choose one PDF and try again.'],
    [413, 'too-large', 'This file is larger than 25 MB. Choose a smaller PDF.'],
    [415, 'unsupported', 'Only PDF files are supported. Choose a PDF and try again.'],
    [422, 'invalid-content', 'This PDF is empty or invalid. Choose a valid PDF and try again.'],
    [500, 'server', 'The server could not complete the request. Please try again later.'],
  ] as const)('maps HTTP %i to a safe upload error', async (status, kind, message) => {
    await establishSession();
    const uploaded = lastValueFrom(service.upload(pdfFile()));

    httpMock
      .expectOne('/documents')
      .flush({ error: 'internal detail that must not reach the user' }, { status, statusText: '' });

    await expect(uploaded).rejects.toEqual({ kind, message });
  });

  it('maps a second CSRF rejection without another retry', async () => {
    await establishSession(STALE_TOKEN);
    const uploaded = lastValueFrom(service.upload(pdfFile()));

    httpMock
      .expectOne('/documents')
      .flush({ error: 'request rejected' }, { status: 403, statusText: '' });
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: FRESH_TOKEN });
    httpMock
      .expectOne('/documents')
      .flush({ error: 'request rejected' }, { status: 403, statusText: '' });

    await expect(uploaded).rejects.toEqual({
      kind: 'forbidden',
      message: 'We could not verify your request. Refresh the page and try again.',
    });
    httpMock.expectNone('/auth/csrf');
  });

  it('maps network failures to a connection message', async () => {
    await establishSession();
    const uploaded = lastValueFrom(service.upload(pdfFile()));

    httpMock.expectOne('/documents').error(new ProgressEvent('network'));

    await expect(uploaded).rejects.toEqual({
      kind: 'network',
      message: 'Cannot reach the server. Check your connection and try again.',
    });
  });

  it('reads one document with the version header and session cookies', async () => {
    await establishSession();
    const result = firstValueFrom(service.getDocument(DOCUMENT.id));

    const request = httpMock.expectOne(`/documents/${DOCUMENT.id}`);
    expect(request.request.method).toBe('GET');
    expect(request.request.headers.get('API-Version')).toBe('1');
    expect(request.request.headers.get('X-CSRF-Token')).toBeNull();
    expect(request.request.withCredentials).toBe(true);
    request.flush(DOCUMENT);

    await expect(result).resolves.toEqual(DOCUMENT);
  });

  it('maps a document read 404 to a not-found error', async () => {
    await establishSession();
    const result = firstValueFrom(service.getDocument(DOCUMENT.id));

    httpMock
      .expectOne(`/documents/${DOCUMENT.id}`)
      .flush({ error: 'document not found' }, { status: 404, statusText: '' });

    await expect(result).rejects.toEqual({
      kind: 'not-found',
      message: DOCUMENT_MESSAGES.notFound,
    });
  });

  it('expires the session on a document read 401 instead of returning a generic failure', async () => {
    await establishSession();
    const result = firstValueFrom(service.getDocument(DOCUMENT.id));

    httpMock.expectOne(`/documents/${DOCUMENT.id}`).flush({}, { status: 401, statusText: '' });
    httpMock.expectOne('/auth/users/me').flush({}, { status: 401, statusText: '' });

    await expect(result).rejects.toEqual({
      kind: 'session-expired',
      message: 'Your session has expired. Please sign in again.',
    });
    expect(auth.currentUser()).toBeNull();
  });

  it('reads the structured summary of a document', async () => {
    await establishSession();
    const result = firstValueFrom(service.getSummary(DOCUMENT.id));

    const request = httpMock.expectOne(`/documents/${DOCUMENT.id}/summary`);
    expect(request.request.method).toBe('GET');
    expect(request.request.headers.get('API-Version')).toBe('1');
    request.flush(SUMMARY);

    await expect(result).resolves.toEqual(SUMMARY);
  });

  it.each([404, 403] as const)(
    'maps a summary read %i to a summary-not-found error without disclosing existence',
    async (status) => {
      await establishSession();
      const result = firstValueFrom(service.getSummary(DOCUMENT.id));

      httpMock
        .expectOne(`/documents/${DOCUMENT.id}/summary`)
        .flush({ error: 'summary not found' }, { status, statusText: '' });

      await expect(result).rejects.toEqual({
        kind: 'summary-not-found',
        message: DOCUMENT_MESSAGES.summaryNotFound,
      });
    },
  );

  it('downloads the summary as a text attachment and reads the filename from the header', async () => {
    await establishSession();
    const result = firstValueFrom(service.downloadSummary(DOCUMENT.id));

    const request = httpMock.expectOne(`/documents/${DOCUMENT.id}/summary/download`);
    expect(request.request.method).toBe('GET');
    expect(request.request.responseType).toBe('blob');
    expect(request.request.headers.get('API-Version')).toBe('1');
    request.flush(new Blob(['Overview\n'], { type: 'text/plain' }), {
      headers: new HttpHeaders({ 'Content-Disposition': 'attachment; filename="report.txt"' }),
      status: 200,
      statusText: 'OK',
    });

    const download = await result;
    expect(download.filename).toBe('report.txt');
    expect(download.blob).toBeInstanceOf(Blob);
  });

  it('falls back to summary.txt when the download carries no filename', async () => {
    await establishSession();
    const result = firstValueFrom(service.downloadSummary(DOCUMENT.id));

    httpMock
      .expectOne(`/documents/${DOCUMENT.id}/summary/download`)
      .flush(new Blob(['x'], { type: 'text/plain' }), { status: 200, statusText: 'OK' });

    await expect(result).resolves.toMatchObject({ filename: 'summary.txt' });
  });

  it('maps a download 404 to a summary-not-found error', async () => {
    await establishSession();
    const result = firstValueFrom(service.downloadSummary(DOCUMENT.id));

    httpMock
      .expectOne(`/documents/${DOCUMENT.id}/summary/download`)
      .flush(new Blob(['summary not found'], { type: 'text/plain' }), {
        status: 404,
        statusText: '',
      });

    await expect(result).rejects.toEqual({
      kind: 'summary-not-found',
      message: DOCUMENT_MESSAGES.summaryNotFound,
    });
  });

  it('maps a download network failure to a connection message', async () => {
    await establishSession();
    const result = firstValueFrom(service.downloadSummary(DOCUMENT.id));

    httpMock
      .expectOne(`/documents/${DOCUMENT.id}/summary/download`)
      .error(new ProgressEvent('network'));

    await expect(result).rejects.toEqual({
      kind: 'network',
      message: DOCUMENT_MESSAGES.network,
    });
  });

  it('applies a streamed event that is newer than the state already held', async () => {
    await establishSession();
    const refreshed = firstValueFrom(service.refresh());
    httpMock.expectOne('/documents').flush({ documents: [DOCUMENT] });
    await refreshed;
    const event = {
      ...DOCUMENT,
      processing_status: 'extracting' as const,
      updated_at: '2026-12-17T11:00:00Z',
    };

    service.applyDocument(event);

    expect(service.documents()).toEqual([event]);
  });

  it('refuses an event that is older than the state already held', async () => {
    await establishSession();
    const newer = {
      ...DOCUMENT,
      processing_status: 'extracting',
      updated_at: '2026-12-17T11:00:00Z',
    };
    const refreshed = firstValueFrom(service.refresh());
    httpMock.expectOne('/documents').flush({ documents: [newer] });
    await refreshed;

    service.applyDocument(DOCUMENT);

    expect(service.documents()).toEqual([newer]);
  });

  it('adds a streamed document the list did not hold, newest first', async () => {
    await establishSession();
    const refreshed = firstValueFrom(service.refresh());
    httpMock.expectOne('/documents').flush({ documents: [] });
    await refreshed;

    service.applyDocument(DOCUMENT);

    expect(service.documents()).toEqual([DOCUMENT]);
  });

  it('requests deletion with the API version, CSRF token, and credentials and accepts 202', async () => {
    await establishSession();
    const result = firstValueFrom(service.deleteDocument(DOCUMENT.id));

    const request = httpMock.expectOne(`/documents/${DOCUMENT.id}`);
    expect(request.request.method).toBe('DELETE');
    expect(request.request.headers.get('API-Version')).toBe('1');
    expect(request.request.headers.get('X-CSRF-Token')).toBe(TOKEN);
    expect(request.request.withCredentials).toBe(true);
    request.flush(null, { status: 202, statusText: 'Accepted' });

    await expect(result).resolves.toBeUndefined();
  });

  it('refreshes a rejected CSRF token and retries deletion once', async () => {
    await establishSession(STALE_TOKEN);
    const result = firstValueFrom(service.deleteDocument(DOCUMENT.id));

    const rejected = httpMock.expectOne(`/documents/${DOCUMENT.id}`);
    expect(rejected.request.method).toBe('DELETE');
    expect(rejected.request.headers.get('X-CSRF-Token')).toBe(STALE_TOKEN);
    rejected.flush({ error: 'request rejected' }, { status: 403, statusText: '' });

    httpMock.expectOne('/auth/csrf').flush({ csrf_token: FRESH_TOKEN });
    const retried = httpMock.expectOne(`/documents/${DOCUMENT.id}`);
    expect(retried.request.method).toBe('DELETE');
    expect(retried.request.headers.get('X-CSRF-Token')).toBe(FRESH_TOKEN);
    retried.flush(null, { status: 202, statusText: 'Accepted' });

    await expect(result).resolves.toBeUndefined();
    httpMock.expectNone('/auth/csrf');
  });

  it('maps a second deletion 403 to a forbidden error without another retry', async () => {
    await establishSession(STALE_TOKEN);
    const result = firstValueFrom(service.deleteDocument(DOCUMENT.id));

    httpMock
      .expectOne(`/documents/${DOCUMENT.id}`)
      .flush({ error: 'request rejected' }, { status: 403, statusText: '' });
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: FRESH_TOKEN });
    httpMock
      .expectOne(`/documents/${DOCUMENT.id}`)
      .flush({ error: 'request rejected' }, { status: 403, statusText: '' });

    await expect(result).rejects.toEqual({
      kind: 'forbidden',
      message: DOCUMENT_MESSAGES.forbidden,
    });
    httpMock.expectNone('/auth/csrf');
  });

  it.each([
    [404, 'not-found', DOCUMENT_MESSAGES.notFound],
    [409, 'request', DOCUMENT_MESSAGES.deleteUploadInProgress],
    [500, 'server', DOCUMENT_MESSAGES.server],
  ] as const)('maps deletion HTTP %i to a safe error', async (status, kind, message) => {
    await establishSession();
    const result = firstValueFrom(service.deleteDocument(DOCUMENT.id));

    httpMock
      .expectOne(`/documents/${DOCUMENT.id}`)
      .flush({ error: 'internal detail that must not surface' }, { status, statusText: '' });

    await expect(result).rejects.toEqual({ kind, message });
  });

  it('treats an unexpected 2xx status on deletion as a contract error', async () => {
    await establishSession();
    const result = firstValueFrom(service.deleteDocument(DOCUMENT.id));

    httpMock
      .expectOne(`/documents/${DOCUMENT.id}`)
      .flush(null, { status: 204, statusText: 'No Content' });

    await expect(result).rejects.toEqual({
      kind: 'contract',
      message: DOCUMENT_MESSAGES.unreadableResponse,
    });
  });

  it('maps a deletion network failure to a connection message', async () => {
    await establishSession();
    const result = firstValueFrom(service.deleteDocument(DOCUMENT.id));

    httpMock.expectOne(`/documents/${DOCUMENT.id}`).error(new ProgressEvent('network'));

    await expect(result).rejects.toEqual({
      kind: 'network',
      message: DOCUMENT_MESSAGES.network,
    });
  });

  it('expires the session on a deletion 401 instead of returning a generic failure', async () => {
    await establishSession();
    const result = firstValueFrom(service.deleteDocument(DOCUMENT.id));

    httpMock.expectOne(`/documents/${DOCUMENT.id}`).flush({}, { status: 401, statusText: '' });
    httpMock.expectOne('/auth/users/me').flush({}, { status: 401, statusText: '' });

    await expect(result).rejects.toEqual({
      kind: 'session-expired',
      message: 'Your session has expired. Please sign in again.',
    });
    expect(auth.currentUser()).toBeNull();
  });
});
