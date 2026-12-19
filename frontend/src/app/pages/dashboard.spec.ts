import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { firstValueFrom } from 'rxjs';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { NotificationsService } from '../notifications/notifications.service';
import { DocumentMetadata } from '../documents/documents.models';
import { DocumentsService } from '../documents/documents.service';
import { Dashboard } from './dashboard';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';

const DOCUMENTS: DocumentMetadata[] = [
  {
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
  },
  {
    id: 'a1b2c3d4-5678-90ab-cdef-1234567890ab',
    original_filename: 'draft.pdf',
    mime_type: 'application/pdf',
    file_extension: '.pdf',
    file_size_bytes: 256 * 1024,
    sha256: 'b'.repeat(64),
    upload_status: 'uploaded',
    processing_status: 'pending',
    processing_error: null,
    deletion_status: 'active',
    completed_at: null,
    created_at: '2026-12-16T10:00:00Z',
    updated_at: '2026-12-16T10:00:00Z',
  },
  {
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
  },
];

describe('Dashboard', () => {
  let fixture: ComponentFixture<Dashboard>;
  let httpMock: HttpTestingController;

  beforeEach(async () => {
    installFakeBroadcastChannel();
    await TestBed.configureTestingModule({
      imports: [Dashboard],
      providers: [provideHttpClientTesting(), provideRouter([])],
    }).compileComponents();

    fixture = TestBed.createComponent(Dashboard);
    httpMock = TestBed.inject(HttpTestingController);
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

  async function renderWithDocuments(documents: DocumentMetadata[] = DOCUMENTS): Promise<void> {
    await renderWithSession(IDENTITY);

    const initialRequest = httpMock.expectOne('/documents');
    initialRequest.flush({ documents });
    fixture.detectChanges();
  }

  it('keeps identity details off the dashboard surface', async () => {
    await renderWithDocuments();

    expect(fixture.nativeElement.textContent).not.toContain(IDENTITY.id);
    expect(fixture.nativeElement.textContent).not.toContain(IDENTITY.email);
    expect(fixture.nativeElement.textContent).not.toContain('User ID');
    expect(fixture.nativeElement.textContent).not.toContain('Email address');
    expect(fixture.nativeElement.textContent).not.toContain('Sign out');
    expect(
      fixture.nativeElement.querySelector('dl[aria-label="Document statistics"]'),
    ).not.toBeNull();
  });

  it('moves focus to the heading so the route change is announced', async () => {
    await renderWithDocuments();

    expect(document.activeElement?.id).toBe('dashboard-heading');
  });

  it('shows nothing but a message while the session is being checked', async () => {
    fixture.detectChanges();
    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Checking your session');
    expect(fixture.nativeElement.querySelector('[aria-busy="true"]')).not.toBeNull();
    expect(fixture.nativeElement.querySelector('svg.animate-spin')).toBeNull();
    expect(fixture.nativeElement.querySelector('dd')).toBeNull();

    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;

    const docRequest = httpMock.expectOne('/documents');
    docRequest.flush({ documents: DOCUMENTS });
    fixture.detectChanges();
  });

  it('shows document statistics when documents load', async () => {
    await renderWithDocuments();

    const stats = new Map<string, string>();
    const terms = fixture.nativeElement.querySelectorAll('dt');
    const descriptions = fixture.nativeElement.querySelectorAll('dd');
    for (let index = 0; index < terms.length; index += 1) {
      stats.set(terms[index].textContent.trim(), descriptions[index].textContent.trim());
    }

    expect(stats.get('Total documents')).toBe('3');
    expect(stats.get('Uploaded')).toBe('3');
    expect(stats.get('Pending processing')).toBe('1');
    expect(stats.get('Processing')).toBe('0');
    expect(stats.get('Completed')).toBe('1');
    expect(stats.get('Failed')).toBe('1');
  });

  it('reflects a later service refresh without reloading', async () => {
    await renderWithDocuments();

    TestBed.inject(DocumentsService).refresh().subscribe();
    httpMock.expectOne('/documents').flush({ documents: [DOCUMENTS[0]] });
    fixture.detectChanges();

    const total = [...fixture.nativeElement.querySelectorAll('dt')]
      .find((term: HTMLElement) => term.textContent.trim() === 'Total documents')
      ?.nextElementSibling?.textContent.trim();
    expect(total).toBe('1');
  });

  it('applies a streamed document event to the statistics without a reload', async () => {
    await renderWithDocuments();

    TestBed.inject(DocumentsService).applyDocument({
      ...DOCUMENTS[1],
      processing_status: 'completed',
      completed_at: '2026-12-17T13:00:00Z',
      updated_at: '2026-12-17T13:00:00Z',
    });
    fixture.detectChanges();

    const stats = new Map<string, string>();
    const terms = fixture.nativeElement.querySelectorAll('dt');
    const descriptions = fixture.nativeElement.querySelectorAll('dd');
    for (let index = 0; index < terms.length; index += 1) {
      stats.set(terms[index].textContent.trim(), descriptions[index].textContent.trim());
    }

    expect(stats.get('Pending processing')).toBe('0');
    expect(stats.get('Completed')).toBe('2');
    httpMock.expectNone('/documents');
  });

  it('shows upload component when authenticated', async () => {
    await renderWithDocuments();

    expect(fixture.nativeElement.querySelector('app-document-upload')).not.toBeNull();
    expect(fixture.nativeElement.textContent).toContain('Upload a document');
  });

  it('shows link to document library', async () => {
    await renderWithDocuments();

    const libraryLink = fixture.nativeElement.querySelector('a[routerLink="/library"]');
    expect(libraryLink).not.toBeNull();
    expect(libraryLink.textContent).toContain('Open document library');
  });

  it('shows loading state while fetching documents', async () => {
    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Loading document overview');
    expect(fixture.nativeElement.querySelector('[aria-busy="true"]')).not.toBeNull();
    expect(fixture.nativeElement.querySelector('svg.animate-spin')).toBeNull();
    const docRequest = httpMock.expectOne('/documents');
    docRequest.flush({ documents: DOCUMENTS });
    fixture.detectChanges();
  });

  it('shows error state and retry button when document load fails', async () => {
    await renderWithSession(IDENTITY);

    const initialRequest = httpMock.expectOne('/documents');
    initialRequest.flush({ error: 'server down' }, { status: 500, statusText: '' });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Could not load document overview');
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
    retryRequest.flush({ documents: DOCUMENTS });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Total documents');
    expect(fixture.nativeElement.textContent).toContain('3');
  });

  it('carries no alert container of its own; the notification region owns announcements', async () => {
    await renderWithDocuments();

    expect(fixture.nativeElement.querySelector('[role="alert"], [role="status"]')).toBeNull();
  });

  it('tells the visitor when the session expired while the page was open', async () => {
    await renderWithDocuments();

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock
      .expectOne('/auth/users/me')
      .flush({ error: 'authentication required' }, { status: 401, statusText: '' });
    await revalidation;
    fixture.detectChanges();

    expect(TestBed.inject(NotificationsService).notifications()[0]?.kind).toBe('warning');
    expect(TestBed.inject(NotificationsService).notifications()[0]?.message).toBe(
      'Your session has expired. Please sign in again.',
    );
    expect(fixture.nativeElement.textContent).toContain('Your session has ended');
  });

  it('reports a server that could not answer', async () => {
    await renderWithDocuments();

    const revalidation = firstValueFrom(TestBed.inject(AuthService).revalidate());
    httpMock.expectOne('/auth/users/me').error(new ProgressEvent('timeout'));
    await revalidation;
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Total documents');
    expect(TestBed.inject(NotificationsService).notifications()[0]?.kind).toBe('danger');
    expect(TestBed.inject(NotificationsService).notifications()[0]?.message).toBe(
      'Cannot reach the server. Check your connection and try again.',
    );
  });
});
