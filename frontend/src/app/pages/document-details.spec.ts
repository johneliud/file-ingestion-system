import { HttpErrorResponse } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { ActivatedRoute, provideRouter, Router } from '@angular/router';
import { of } from 'rxjs';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { DocumentsService } from '../documents/documents.service';
import { DocumentMetadata, SummaryResponse } from '../documents/documents.models';
import { NotificationsService } from '../notifications/notifications.service';
import { DocumentDetails } from './document-details';

const ID = 'f37f7a5f-33f3-4e91-a59b-e5a41b0f84a5';

const COMPLETED: DocumentMetadata = {
  id: ID,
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

const SUMMARY: SummaryResponse = {
  document_id: ID,
  summary: {
    overview: 'The document reports revenue for two quarters.',
    key_points: ['Quarter one revenue', 'Quarter two revenue'],
    important_findings: ['Quarter two grew'],
    conclusions: ['Revenue is recorded per quarter.'],
    notable_details: ['Two pages of revenue figures.'],
  },
  created_at: '2026-12-17T12:00:00Z',
  updated_at: '2026-12-17T12:01:00Z',
};

const EMPTY_SUMMARY: SummaryResponse = {
  document_id: ID,
  summary: {
    overview: '',
    key_points: [],
    important_findings: [],
    conclusions: [],
    notable_details: [],
  },
  created_at: '2026-12-17T12:00:00Z',
  updated_at: '2026-12-17T12:00:00Z',
};

const PENDING_NON_PDF: DocumentMetadata = {
  ...COMPLETED,
  original_filename: 'notes.txt',
  mime_type: 'text/plain',
  file_extension: '.txt',
  processing_status: 'pending',
  completed_at: null,
};

const EXTRACTING: DocumentMetadata = {
  ...COMPLETED,
  processing_status: 'extracting',
  completed_at: null,
  updated_at: '2026-12-17T12:30:00Z',
};

const COMPLETED_LATER: DocumentMetadata = {
  ...COMPLETED,
  updated_at: '2026-12-17T13:00:00Z',
};

const PENDING_PDF: DocumentMetadata = {
  ...COMPLETED,
  processing_status: 'pending',
  completed_at: null,
};

const FAILED_PROCESSING: DocumentMetadata = {
  ...COMPLETED,
  processing_status: 'failed',
  processing_error: { category: 'processing', message: 'The document could not be processed.' },
  completed_at: null,
};

const FAILED_UPLOAD: DocumentMetadata = {
  ...COMPLETED,
  upload_status: 'failed',
  processing_status: 'pending',
  processing_error: { category: 'upload', message: 'The file upload did not complete.' },
  completed_at: null,
};

const DELETING: DocumentMetadata = {
  ...COMPLETED,
  deletion_status: 'deleting',
};

function provideRoute(id: string = ID): { provide: typeof ActivatedRoute; useValue: object } {
  return {
    provide: ActivatedRoute,
    useValue: {
      paramMap: of(new Map([['id', id]])),
      snapshot: { paramMap: new Map([['id', id]]) },
    },
  };
}

describe('DocumentDetails', () => {
  let fixture: ComponentFixture<DocumentDetails>;
  let httpMock: HttpTestingController;
  let notifications: NotificationsService;

  beforeEach(async () => {
    installFakeBroadcastChannel();
    await TestBed.configureTestingModule({
      imports: [DocumentDetails],
      providers: [provideHttpClientTesting(), provideRouter([]), provideRoute()],
    }).compileComponents();

    fixture = TestBed.createComponent(DocumentDetails);
    httpMock = TestBed.inject(HttpTestingController);
    notifications = TestBed.inject(NotificationsService);
  });

  afterEach(() => {
    for (const notification of notifications.notifications()) {
      notifications.dismiss(notification.id);
    }
    httpMock.verify();
    vi.unstubAllGlobals();
  });

  function flushDocument(document: DocumentMetadata): void {
    httpMock.expectOne(`/documents/${ID}`).flush(document);
    fixture.detectChanges();
  }

  function flushSummary(summary: SummaryResponse): void {
    httpMock.expectOne(`/documents/${ID}/summary`).flush(summary);
    fixture.detectChanges();
  }

  function stageTexts(): readonly string[] {
    return Array.from<Element>(fixture.nativeElement.querySelectorAll('ol > li')).map((item) =>
      `${item.children[0]?.textContent?.trim() ?? ''} ${
        item.children[1]?.textContent?.trim() ?? ''
      }`.trim(),
    );
  }

  function renderCompleted(summary: SummaryResponse = SUMMARY): void {
    fixture.detectChanges();
    flushDocument(COMPLETED);
    flushSummary(summary);
  }

  it('shows loading state while the document is fetched', () => {
    fixture.detectChanges();
    expect(fixture.nativeElement.textContent).toContain('Loading this document');
    expect(fixture.nativeElement.querySelector('[aria-busy="true"]')).not.toBeNull();
    expect(fixture.nativeElement.querySelector('svg.animate-spin')).toBeNull();

    httpMock.expectOne(`/documents/${ID}`).flush(COMPLETED);
    fixture.detectChanges();
    expect(fixture.nativeElement.textContent).toContain('Loading summary');
    expect(fixture.nativeElement.querySelector('[aria-busy="true"]')).not.toBeNull();
    httpMock.expectOne(`/documents/${ID}/summary`).flush(SUMMARY);
    fixture.detectChanges();
    expect(fixture.nativeElement.querySelector('[aria-busy="true"]')).toBeNull();
  });

  it('renders document metadata and separated lifecycle states for a completed PDF', () => {
    renderCompleted();

    const text = fixture.nativeElement.textContent as string;
    expect(text).toContain('report.pdf');
    expect(text).toContain('128.0 KB');
    expect(text).toContain('Upload status');
    expect(text).toContain('Processing status');
    expect(text).toContain('Deletion status');
    expect(text).toContain('Uploaded');
    expect(text).toContain('Completed');
    expect(text).toContain('Active');
  });

  it('moves focus to the document heading after it loads', () => {
    renderCompleted();
    expect(document.activeElement?.id).toBe('details-heading');
  });

  it('renders every structured summary section with the download action', () => {
    renderCompleted();

    const text = fixture.nativeElement.textContent as string;
    expect(text).toContain('The document reports revenue for two quarters.');
    expect(text).toContain('Quarter one revenue');
    expect(text).toContain('Quarter two grew');
    expect(text).toContain('Revenue is recorded per quarter.');
    expect(text).toContain('Two pages of revenue figures.');
    const downloadButton = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button'),
    ).find((button) => button.textContent?.includes('Download'));
    expect(downloadButton).toBeDefined();
  });

  it('shows a per-section empty state for every empty summary field', () => {
    renderCompleted(EMPTY_SUMMARY);

    const text = fixture.nativeElement.textContent as string;
    expect(text).toContain('No overview was generated.');
    expect(text).toContain('No key points were recorded.');
    expect(text).toContain('No important findings were recorded.');
    expect(text).toContain('No conclusions were recorded.');
    expect(text).toContain('No notable details were recorded.');
  });

  it('shows a missing-summary empty state when the summary read returns 404', () => {
    fixture.detectChanges();
    flushDocument(COMPLETED);
    httpMock
      .expectOne(`/documents/${ID}/summary`)
      .flush({ error: 'summary not found' }, { status: 404, statusText: '' });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain(
      'No summary is available for this document yet.',
    );
    const downloadButton = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button'),
    ).find((button) => button.textContent?.includes('Download'));
    expect(downloadButton).toBeUndefined();
  });

  it('shows a retryable error when the summary read fails on the server', () => {
    fixture.detectChanges();
    flushDocument(COMPLETED);
    httpMock
      .expectOne(`/documents/${ID}/summary`)
      .flush({ error: 'boom' }, { status: 500, statusText: '' });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Could not load the summary');

    const retry = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button'),
    ).find((button) => button.textContent?.includes('Try again'));
    retry?.click();
    httpMock.expectOne(`/documents/${ID}/summary`).flush(SUMMARY);
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain(
      'The document reports revenue for two quarters.',
    );
  });

  it('represents a non-PDF pending document honestly without implying active work', () => {
    fixture.detectChanges();
    flushDocument(PENDING_NON_PDF);

    const text = fixture.nativeElement.textContent as string;
    expect(text).toContain('Processing is not available for this format in Phase 1.');
    expect(text).not.toContain('A summary will appear');
    const downloadButton = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button'),
    ).find((button) => button.textContent?.includes('Download'));
    expect(downloadButton).toBeUndefined();
    httpMock.expectNone(`/documents/${ID}/summary`);
  });

  it('shows an in-progress narrative for a PDF waiting to be summarized', () => {
    fixture.detectChanges();
    flushDocument(PENDING_PDF);

    expect(fixture.nativeElement.textContent).toContain(
      'A summary will appear once processing completes.',
    );
    httpMock.expectNone(`/documents/${ID}/summary`);
  });

  it('shows the safe processing failure message for a failed processing job', () => {
    fixture.detectChanges();
    flushDocument(FAILED_PROCESSING);

    const text = fixture.nativeElement.textContent as string;
    expect(text).toContain('Processing failed');
    expect(text).toContain('The document could not be processed.');
    httpMock.expectNone(`/documents/${ID}/summary`);
  });

  it('shows the bounded upload failure message for a failed upload', () => {
    fixture.detectChanges();
    flushDocument(FAILED_UPLOAD);

    const text = fixture.nativeElement.textContent as string;
    expect(text).toContain('Upload failed');
    expect(text).toContain('The file upload did not complete.');
  });

  it('notifies when the document is scheduled for deletion', () => {
    fixture.detectChanges();
    flushDocument(DELETING);
    flushSummary(SUMMARY);
    expect(fixture.nativeElement.textContent).toContain('scheduled for deletion');
  });

  it('shows a terminal not-found state without a retry button', () => {
    fixture.detectChanges();
    httpMock
      .expectOne(`/documents/${ID}`)
      .flush({ error: 'document not found' }, { status: 404, statusText: '' });
    fixture.detectChanges();

    const text = fixture.nativeElement.textContent as string;
    expect(text).toContain('Document not found');
    const retry = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button'),
    ).find((button) => button.textContent?.includes('Try again'));
    expect(retry).toBeUndefined();
    expect(fixture.nativeElement.querySelector('a[href="/library"]')).not.toBeNull();
  });

  it('shows a retryable server error and re-requests the document on retry', () => {
    fixture.detectChanges();
    httpMock
      .expectOne(`/documents/${ID}`)
      .flush({ error: 'boom' }, { status: 500, statusText: '' });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Could not load this document');

    const retry = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button'),
    ).find((button) => button.textContent?.includes('Try again'));
    retry?.click();
    httpMock.expectOne(`/documents/${ID}`).flush(COMPLETED);
    fixture.detectChanges();
    httpMock.expectOne(`/documents/${ID}/summary`).flush(SUMMARY);
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('report.pdf');
  });

  it('invites sign-in when the document read reports an expired session', () => {
    fixture.detectChanges();
    httpMock.expectOne(`/documents/${ID}`).flush({}, { status: 401, statusText: '' });
    httpMock.expectOne('/auth/users/me').flush({}, { status: 401, statusText: '' });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain('Your session has ended');
    expect(fixture.nativeElement.querySelector('a[href="/login"]')).not.toBeNull();
  });

  it('downloads the summary and announces success', () => {
    if (typeof URL.createObjectURL !== 'function') {
      URL.createObjectURL = () => 'blob:mock';
    }
    if (typeof URL.revokeObjectURL !== 'function') {
      URL.revokeObjectURL = () => undefined;
    }
    const createUrl = vi.spyOn(URL, 'createObjectURL');
    const revokeUrl = vi.spyOn(URL, 'revokeObjectURL');
    renderCompleted();

    const downloadButton = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button'),
    ).find((button) => button.textContent?.includes('Download'));
    downloadButton?.click();
    fixture.detectChanges();

    const request = httpMock.expectOne(`/documents/${ID}/summary/download`);
    expect(request.request.responseType).toBe('blob');
    request.flush(new Blob(['Overview\n'], { type: 'text/plain' }), {
      headers: { 'Content-Disposition': 'attachment; filename="report.txt"' },
      status: 200,
      statusText: 'OK',
    });
    fixture.detectChanges();

    expect(createUrl).toHaveBeenCalled();
    expect(revokeUrl).toHaveBeenCalled();
    expect(notifications.notifications()[0]?.message).toBe('Summary downloaded.');
  });

  it('surfaces a safe error when the summary download fails', () => {
    renderCompleted();

    const downloadButton = Array.from<HTMLButtonElement>(
      fixture.nativeElement.querySelectorAll('button'),
    ).find((button) => button.textContent?.includes('Download'));
    downloadButton?.click();
    fixture.detectChanges();

    httpMock
      .expectOne(`/documents/${ID}/summary/download`)
      .flush(new Blob(['summary not found'], { type: 'text/plain' }), {
        status: 404,
        statusText: '',
      });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).toContain(
      'No summary is available for this document yet.',
    );
  });

  it('keeps the raw backend error out of the not-found rendering', () => {
    fixture.detectChanges();
    httpMock
      .expectOne(`/documents/${ID}`)
      .flush({ error: 'internal detail that must not surface' }, { status: 404, statusText: '' });
    fixture.detectChanges();

    expect(fixture.nativeElement.textContent).not.toContain(
      'internal detail that must not surface',
    );
    expect(() => new HttpErrorResponse({ status: 404 })).not.toThrow();
  });

  it('shows a live document update on the detail view', () => {
    fixture.detectChanges();
    flushDocument(PENDING_PDF);
    TestBed.inject(DocumentsService).applyDocument(EXTRACTING);
    fixture.detectChanges();

    expect(stageTexts()).toContain('Extracting In progress');
    httpMock.expectNone(`/documents/${ID}/summary`);
  });

  it('reads the summary when a live update completes the document', () => {
    fixture.detectChanges();
    flushDocument(PENDING_PDF);
    TestBed.inject(DocumentsService).applyDocument(COMPLETED_LATER);
    fixture.detectChanges();

    httpMock.expectOne(`/documents/${ID}/summary`).flush(SUMMARY);
    fixture.detectChanges();

    expect(stageTexts()).toContain('Completed Done');
  });
});
