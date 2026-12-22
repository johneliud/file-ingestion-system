import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { Router, provideRouter } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { NotificationsService } from '../notifications/notifications.service';
import { DocumentMetadata } from '../documents/documents.models';
import { DocumentsService } from '../documents/documents.service';
import { DocumentLibrary } from './document-library';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';

const PDF_DOCUMENT: DocumentMetadata = {
  id: 'f37f7a5f-33f3-4e91-a59b-e5a41b0f84a5',
  original_filename: 'report.pdf',
  mime_type: 'application/pdf',
  file_extension: '.pdf',
  file_size_bytes: 128 * 1024,
  sha256: 'a'.repeat(64),
  upload_status: 'uploaded',
  processing_status: 'completed',
  processing_error: null,
  deletion_status: 'active',
  completed_at: '2026-12-17T12:00:00Z',
  created_at: '2026-12-17T10:00:00Z',
  updated_at: '2026-12-17T12:00:00Z',
};

const NON_PDF_PENDING: DocumentMetadata = {
  id: 'a1b2c3d4-5678-90ab-cdef-1234567890ab',
  original_filename: 'notes.txt',
  mime_type: 'text/plain',
  file_extension: '.txt',
  file_size_bytes: 2048,
  sha256: 'b'.repeat(64),
  upload_status: 'uploaded',
  processing_status: 'pending',
  processing_error: null,
  deletion_status: 'active',
  completed_at: null,
  created_at: '2026-12-16T10:00:00Z',
  updated_at: '2026-12-16T10:00:00Z',
};

const FAILED_PROCESSING: DocumentMetadata = {
  id: 'b2c3d4e5-6789-01ab-cdef-234567890abc',
  original_filename: 'failed.pdf',
  mime_type: 'application/pdf',
  file_extension: '.pdf',
  file_size_bytes: 512 * 1024,
  sha256: 'c'.repeat(64),
  upload_status: 'uploaded',
  processing_status: 'failed',
  processing_error: { category: 'processing', message: 'Extraction timed out' },
  deletion_status: 'active',
  completed_at: null,
  created_at: '2026-12-15T10:00:00Z',
  updated_at: '2026-12-15T11:00:00Z',
};

const FAILED_UPLOAD: DocumentMetadata = {
  ...FAILED_PROCESSING,
  id: 'c3d4e5f6-7890-12ab-cdef-34567890abcd',
  original_filename: 'failed-upload.pdf',
  upload_status: 'failed',
  processing_status: 'pending',
  processing_error: { category: 'upload', message: 'The file upload did not complete.' },
  completed_at: null,
};

const PENDING_PDF: DocumentMetadata = {
  ...PDF_DOCUMENT,
  processing_status: 'pending',
  completed_at: null,
  updated_at: '2026-12-17T10:00:00Z',
};

const EXTRACTING: DocumentMetadata = {
  ...PENDING_PDF,
  processing_status: 'extracting',
  updated_at: '2026-12-17T11:00:00Z',
};

describe('DocumentLibrary', () => {
  let fixture: ComponentFixture<DocumentLibrary>;
  let httpMock: HttpTestingController;
  let router: Router;

  beforeEach(async () => {
    installFakeBroadcastChannel();
    await TestBed.configureTestingModule({
      imports: [DocumentLibrary],
      providers: [provideHttpClientTesting(), provideRouter([])],
    }).compileComponents();

    fixture = TestBed.createComponent(DocumentLibrary);
    httpMock = TestBed.inject(HttpTestingController);
    router = TestBed.inject(Router);
  });

  afterEach(() => {
    const service = TestBed.inject(NotificationsService);
    for (const notification of service.notifications()) {
      service.dismiss(notification.id);
    }
    httpMock.verify();
    vi.unstubAllGlobals();
  });

  async function renderWithSession(body: object | null = IDENTITY, status = 200): Promise<void> {
    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').flush(body, { status, statusText: '' });
    if (body !== null) {
      httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    }
    await revalidation;
    fixture.detectChanges();
  }

  async function renderWithDocuments(documents: DocumentMetadata[]): Promise<void> {
    await renderWithSession(IDENTITY);

    const initialRequest = httpMock.expectOne('/documents');
    initialRequest.flush({ documents });
    fixture.detectChanges();
  }

  it('shows loading state while fetching documents initially', async () => {
    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;
    fixture.detectChanges();

    const initialRequest = httpMock.expectOne('/documents');
    expect(initialRequest.request.method).toBe('GET');
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Loading your documents');
    expect(fixture.nativeElement.querySelector('[aria-busy="true"]')).not.toBeNull();
    expect(fixture.nativeElement.querySelector('svg.animate-spin')).toBeNull();
    expect(fixture.nativeElement.querySelector('table')).toBeNull();

    initialRequest.flush({ documents: [PDF_DOCUMENT] });
    fixture.detectChanges();
  });

  it('renders document list with all columns when documents load', async () => {
    await renderWithDocuments([PDF_DOCUMENT]);

    expect(fixture.nativeElement.textContent).toContain('report.pdf');
    expect(fixture.nativeElement.textContent).toContain('.PDF');
    expect(fixture.nativeElement.textContent).toContain('128.0 KB');
    expect(fixture.nativeElement.textContent).toContain('Uploaded');
    expect(fixture.nativeElement.textContent).toContain('Completed');
    expect(
      fixture.nativeElement.querySelector(
        'a[href="/documents/f37f7a5f-33f3-4e91-a59b-e5a41b0f84a5"]',
      ),
    ).not.toBeNull();
  });

  it('applies a streamed document event to the rendered row without a reload', async () => {
    await renderWithDocuments([PENDING_PDF]);

    TestBed.inject(DocumentsService).applyDocument(EXTRACTING);
    fixture.detectChanges();

    const rows = fixture.nativeElement.querySelectorAll('table tbody tr');
    expect(rows).toHaveLength(1);
    expect(rows[0].textContent).toContain('Extracting');
    httpMock.expectNone('/documents');
  });

  it('shows processing note for non-PDF pending documents', async () => {
    await renderWithDocuments([NON_PDF_PENDING]);

    expect(fixture.nativeElement.textContent).toContain('notes.txt');
    expect(fixture.nativeElement.textContent).toContain('.TXT');
    expect(fixture.nativeElement.textContent).toContain('Pending');
    expect(fixture.nativeElement.textContent).toContain(
      'Processing not available for this format in Phase 1.',
    );
  });

  it('shows processing error for failed documents', async () => {
    await renderWithDocuments([FAILED_PROCESSING]);

    expect(fixture.nativeElement.textContent).toContain('failed.pdf');
    expect(fixture.nativeElement.textContent).toContain('Failed');
    expect(fixture.nativeElement.textContent).toContain('Processing failed: Extraction timed out');
  });

  it('shows the bounded upload failure message for failed uploads', async () => {
    await renderWithDocuments([FAILED_UPLOAD]);

    expect(fixture.nativeElement.textContent).toContain('failed-upload.pdf');
    expect(fixture.nativeElement.textContent).toContain('The file upload did not complete.');
    expect(fixture.nativeElement.textContent).not.toContain('Processing failed');
  });

  it('shows empty state when no documents exist', async () => {
    await renderWithDocuments([]);

    expect(fixture.nativeElement.textContent).toContain('No documents yet');
    expect(fixture.nativeElement.textContent).toContain('Upload a PDF to get started');
    expect(fixture.nativeElement.querySelector('a[routerLink="/dashboard"]')).not.toBeNull();
  });

  it('shows error state and retry button when document load fails', async () => {
    await renderWithSession(IDENTITY);

    const initialRequest = httpMock.expectOne('/documents');
    initialRequest.flush({ error: 'server down' }, { status: 500, statusText: '' });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Could not load documents');
    expect(fixture.nativeElement.textContent).toContain(
      'The server could not complete the request',
    );
    expect(fixture.nativeElement.querySelector('button')).not.toBeNull();
  });

  it('retries load when retry button is clicked', async () => {
    await renderWithSession(IDENTITY);

    const initialRequest = httpMock.expectOne('/documents');
    initialRequest.flush({ error: 'server down' }, { status: 500, statusText: '' });
    fixture.detectChanges();

    const retryButton = fixture.nativeElement.querySelector('button');
    retryButton.click();
    fixture.detectChanges();

    const retryRequest = httpMock.expectOne('/documents');
    expect(retryRequest.request.method).toBe('GET');
    retryRequest.flush({ documents: [PDF_DOCUMENT] });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('report.pdf');
  });

  it('moves focus to heading on route change', async () => {
    await renderWithDocuments([PDF_DOCUMENT]);

    expect(document.activeElement?.id).toBe('library-heading');
  });

  it('shows session expired message when revalidation fails', async () => {
    await renderWithSession(IDENTITY);
    const initialRequest = httpMock.expectOne('/documents');
    initialRequest.flush({ documents: [PDF_DOCUMENT] });
    fixture.detectChanges();

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock
      .expectOne('/auth/users/me')
      .flush({ error: 'authentication required' }, { status: 401, statusText: '' });
    await revalidation;
    fixture.detectChanges();

    expect(TestBed.inject(NotificationsService).notifications()[0]?.kind).toBe('warning');
    expect(fixture.nativeElement.textContent).toContain('Your session has ended');
  });

  it('shows network error when request fails', async () => {
    await renderWithSession(IDENTITY);
    const initialRequest = httpMock.expectOne('/documents');
    initialRequest.flush({ documents: [PDF_DOCUMENT] });
    fixture.detectChanges();

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').error(new ProgressEvent('timeout'));
    await revalidation;
    fixture.detectChanges();

    expect(TestBed.inject(NotificationsService).notifications()[0]?.kind).toBe('danger');
    expect(TestBed.inject(NotificationsService).notifications()[0]?.message).toBe(
      'Cannot reach the server. Check your connection and try again.',
    );
  });
});
