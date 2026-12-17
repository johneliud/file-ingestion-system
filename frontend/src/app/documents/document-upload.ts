import { HttpEventType, HttpResponse } from '@angular/common/http';
import { Component, DestroyRef, computed, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';

import { NotificationsService } from '../notifications/notifications.service';
import { DocumentError, isDocumentError } from './documents.models';
import { DocumentsService } from './documents.service';

export const MAX_UPLOAD_BYTES = 25 * 1024 * 1024;

@Component({
  selector: 'app-document-upload',
  templateUrl: './document-upload.html',
})
export class DocumentUpload {
  private readonly documents = inject(DocumentsService);
  private readonly notifications = inject(NotificationsService);
  private readonly destroyRef = inject(DestroyRef);

  protected readonly selectedFile = signal<File | null>(null);
  protected readonly uploading = signal(false);
  protected readonly progress = signal(0);
  protected readonly error = signal<string | null>(null);
  protected readonly invalidSelection = signal(false);
  protected readonly uploadProgressLabel = computed(
    () => `Upload transfer progress: ${this.progress()}%`,
  );

  protected selectFile(input: HTMLInputElement): void {
    const file = input.files?.[0] ?? null;
    this.error.set(null);
    this.invalidSelection.set(false);

    if (file === null) {
      this.selectedFile.set(null);
      return;
    }

    const validationError = validatePdf(file);
    if (validationError !== null) {
      this.selectedFile.set(null);
      this.invalidSelection.set(true);
      this.error.set(validationError);
      input.value = '';
      return;
    }

    this.selectedFile.set(file);
  }

  protected upload(input: HTMLInputElement, event: Event): void {
    event.preventDefault();
    if (this.uploading()) {
      return;
    }

    const file = this.selectedFile();
    if (file === null) {
      this.invalidSelection.set(true);
      this.error.set('Choose a PDF to upload.');
      input.focus();
      return;
    }

    this.uploading.set(true);
    this.progress.set(0);
    this.error.set(null);
    this.invalidSelection.set(false);

    this.documents
      .upload(file)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (uploadEvent) => {
          switch (uploadEvent.type) {
            case HttpEventType.Sent:
              this.progress.set(0);
              break;
            case HttpEventType.UploadProgress:
              this.progress.set(
                progressPercentage(uploadEvent.loaded, uploadEvent.total ?? file.size),
              );
              break;
            case HttpEventType.Response:
              this.completeUpload(input, uploadEvent);
              break;
          }
        },
        error: (error: unknown) => {
          this.uploading.set(false);
          const failure = asDocumentError(error);
          this.invalidSelection.set(
            ['request', 'too-large', 'unsupported', 'invalid-content'].includes(failure.kind),
          );
          this.error.set(failure.kind === 'session-expired' ? null : failure.message);
        },
      });
  }

  private completeUpload(
    input: HTMLInputElement,
    response: HttpResponse<{ original_filename: string }>,
  ): void {
    const filename = response.body?.original_filename ?? this.selectedFile()?.name ?? 'PDF';
    this.uploading.set(false);
    this.progress.set(100);
    this.selectedFile.set(null);
    this.invalidSelection.set(false);
    this.error.set(null);
    input.value = '';
    this.notifications.success(`${filename} uploaded successfully. Processing starts next.`);

    this.documents
      .refresh()
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        error: () => {
          this.error.set(
            `${filename} was uploaded, but the document list could not be refreshed. Reload the page to see the latest state.`,
          );
        },
      });
  }
}

function validatePdf(file: File): string | null {
  const hasPdfExtension = file.name.toLowerCase().endsWith('.pdf');
  const hasPdfMime = file.type === 'application/pdf';
  if (!hasPdfExtension || (file.type !== '' && !hasPdfMime)) {
    return 'Only PDF files are supported. Choose a file with a .pdf extension.';
  }
  if (file.size > MAX_UPLOAD_BYTES) {
    return 'This file is larger than 25 MB. Choose a smaller PDF.';
  }
  return null;
}

function progressPercentage(loaded: number, total: number): number {
  if (total <= 0) {
    return 0;
  }
  return Math.min(100, Math.round((loaded / total) * 100));
}

function asDocumentError(error: unknown): DocumentError {
  return isDocumentError(error)
    ? error
    : { kind: 'contract', message: 'The upload failed. Please try again.' };
}
