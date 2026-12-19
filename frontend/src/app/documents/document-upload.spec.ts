import { HttpEventType } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { firstValueFrom } from 'rxjs';

import { installFakeBroadcastChannel } from '../auth/broadcast-channel.fake';
import { AuthService } from '../auth/auth.service';
import { NotificationsService } from '../notifications/notifications.service';
import { DocumentMetadata } from './documents.models';
import { DocumentUpload, MAX_UPLOAD_BYTES } from './document-upload';
import { DocumentsService } from './documents.service';

const IDENTITY = { id: '4f6d1c9e-0f7a-4b6c-9f31-6f5f8f0f2c11', email: 'ada@example.com' };
const TOKEN = 'synchronizer-token-of-the-current-session';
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

function pdfFile(name = 'report.pdf'): File {
  return new File(['%PDF-1.7\n%%EOF\n'], name, { type: 'application/pdf' });
}

describe('DocumentUpload', () => {
  let fixture: ComponentFixture<DocumentUpload>;
  let httpMock: HttpTestingController;

  beforeEach(() => {
    installFakeBroadcastChannel();
    TestBed.configureTestingModule({
      imports: [DocumentUpload],
      providers: [provideHttpClientTesting()],
    });
    httpMock = TestBed.inject(HttpTestingController);
  });

  afterEach(() => {
    const notifications = TestBed.inject(NotificationsService);
    for (const notification of notifications.notifications()) {
      notifications.dismiss(notification.id);
    }
    httpMock.verify();
    vi.unstubAllGlobals();
  });

  async function render(): Promise<void> {
    const auth = TestBed.inject(AuthService);
    const revalidation = firstValueFrom(auth.revalidate());
    httpMock.expectOne('/auth/users/me').flush(IDENTITY);
    httpMock.expectOne('/auth/csrf').flush({ csrf_token: TOKEN });
    await revalidation;
    fixture = TestBed.createComponent(DocumentUpload);
    fixture.detectChanges();
  }

  function input(): HTMLInputElement {
    const element = fixture.nativeElement.querySelector('#document-file');
    if (!(element instanceof HTMLInputElement)) {
      throw new Error('file input is missing');
    }
    return element;
  }

  function select(file: File): void {
    Object.defineProperty(input(), 'files', { configurable: true, value: [file] });
    input().dispatchEvent(new Event('change'));
    fixture.detectChanges();
  }

  function submit(): void {
    const form = fixture.nativeElement.querySelector('form') as HTMLFormElement;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    fixture.detectChanges();
  }

  it('exposes an accessible single-PDF input and persistent format guidance', async () => {
    await render();
    const fileInput = input();

    expect(fileInput.labels?.[0]?.textContent).toBe('PDF file');
    expect(fileInput.accept).toBe('.pdf,application/pdf');
    expect(fileInput.required).toBe(true);
    expect(fileInput.multiple).toBe(false);
    expect(fileInput.getAttribute('aria-describedby')).toBe('document-file-hint');
    expect(fixture.nativeElement.querySelector('#document-file-hint').textContent).toContain(
      'PDF only. Maximum file size: 25 MB.',
    );
    expect(fixture.nativeElement.querySelector('button[type="submit"]').textContent).toContain(
      'Upload PDF',
    );
  });

  it('rejects a non-PDF selection without calling the API', async () => {
    await render();
    const upload = vi.spyOn(TestBed.inject(DocumentsService), 'upload');

    select(new File(['plain text'], 'notes.txt', { type: 'text/plain' }));

    expect(upload).not.toHaveBeenCalled();
    expect(input().getAttribute('aria-invalid')).toBe('true');
    expect(input().getAttribute('aria-describedby')).toContain('document-file-error');
    expect(fixture.nativeElement.querySelector('[role="alert"]').textContent).toContain(
      'Only PDF files are supported.',
    );
  });

  it('rejects an oversized PDF before upload', async () => {
    await render();
    const upload = vi.spyOn(TestBed.inject(DocumentsService), 'upload');
    const oversized = new File([new Uint8Array(MAX_UPLOAD_BYTES + 1)], 'large.pdf', {
      type: 'application/pdf',
    });

    select(oversized);

    expect(upload).not.toHaveBeenCalled();
    expect(fixture.nativeElement.querySelector('[role="alert"]').textContent).toContain(
      'This file is larger than 25 MB.',
    );
  });

  it('rejects a spoofed MIME type even when the filename ends in .pdf', async () => {
    await render();

    select(new File(['plain text'], 'spoofed.pdf', { type: 'text/plain' }));

    expect(fixture.nativeElement.querySelector('[role="alert"]').textContent).toContain(
      'Only PDF files are supported.',
    );
    httpMock.expectNone('/documents');
  });

  it('shows transfer progress, blocks duplicate submission, and refreshes after success', async () => {
    await render();
    const documents = TestBed.inject(DocumentsService);
    const upload = vi.spyOn(documents, 'upload');
    select(pdfFile());

    submit();
    submit();

    expect(upload).toHaveBeenCalledTimes(1);
    const request = httpMock.expectOne('/documents');
    expect(input().disabled).toBe(true);
    expect(fixture.nativeElement.querySelector('button[type="submit"]').disabled).toBe(true);

    request.event({ type: HttpEventType.UploadProgress, loaded: 50, total: 100 });
    fixture.detectChanges();
    const progress = fixture.nativeElement.querySelector('progress') as HTMLProgressElement;
    expect(progress.value).toBe(50);
    expect(progress.getAttribute('aria-label')).toBe('Upload transfer progress: 50%');
    expect(fixture.nativeElement.textContent).toContain(
      'Transfer progress only. Processing starts after upload.',
    );

    request.flush(DOCUMENT, { status: 201, statusText: 'Created' });
    const refreshed = httpMock.expectOne('/documents');
    expect(refreshed.request.method).toBe('GET');
    refreshed.flush({ documents: [DOCUMENT] });
    fixture.detectChanges();

    expect(documents.documents()).toEqual([DOCUMENT]);
    expect(TestBed.inject(NotificationsService).notifications()[0]?.message).toBe(
      'report.pdf uploaded successfully. Processing starts next.',
    );
    expect(input().disabled).toBe(false);
    expect(fixture.nativeElement.querySelector('progress')).toBeNull();
    expect(fixture.nativeElement.textContent).not.toContain('Selected:');
  });

  it('restores the form and announces a safe server failure', async () => {
    await render();
    select(pdfFile());
    submit();

    httpMock
      .expectOne('/documents')
      .flush({ error: 'internal storage detail' }, { status: 500, statusText: '' });
    fixture.detectChanges();

    expect(input().disabled).toBe(false);
    expect(fixture.nativeElement.querySelector('[role="alert"]').textContent).toContain(
      'The server could not complete the request. Please try again later.',
    );
    expect(fixture.nativeElement.textContent).not.toContain('internal storage detail');
    expect(fixture.nativeElement.textContent).toContain('Selected:');
  });

  it('distinguishes a refresh failure from a failed upload', async () => {
    await render();
    select(pdfFile());
    submit();

    httpMock.expectOne('/documents').flush(DOCUMENT, { status: 201, statusText: 'Created' });
    httpMock
      .expectOne('/documents')
      .flush({ error: 'internal server error' }, { status: 500, statusText: '' });
    fixture.detectChanges();

    expect(TestBed.inject(NotificationsService).notifications()[0]?.kind).toBe('success');
    expect(fixture.nativeElement.querySelector('[role="alert"]').textContent).toContain(
      'report.pdf was uploaded, but the document list could not be refreshed.',
    );
  });
});
