import {
  AfterViewInit,
  Component,
  DestroyRef,
  computed,
  ElementRef,
  effect,
  inject,
  signal,
  viewChild,
} from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';

import { DocumentsService } from '../documents/documents.service';
import {
  DocumentMetadata,
  DocumentProcessingStatus,
  DocumentUploadStatus,
  isDocumentError,
} from '../documents/documents.models';
import {
  LIVE_STATUS_DOT_CLASSES,
  LIVE_STATUS_LABELS,
  DocumentsLiveService,
  LiveUpdateStatus,
} from '../documents/documents-live.service';
import { AuthService } from '../auth/auth.service';
import { NotificationsService } from '../notifications/notifications.service';

@Component({
  selector: 'app-document-library',
  imports: [RouterLink],
  templateUrl: './document-library.html',
})
export class DocumentLibrary implements AfterViewInit {
  private readonly documentsService = inject(DocumentsService);
  private readonly liveUpdates = inject(DocumentsLiveService);
  private readonly auth = inject(AuthService);
  private readonly notifications = inject(NotificationsService);
  private readonly destroyRef = inject(DestroyRef);
  private readonly heading = viewChild<ElementRef<HTMLElement>>('libraryHeading');

  protected readonly isLoading = signal(false);
  protected readonly error = signal<string | null>(null);
  protected readonly documents = this.documentsService.documents;
  protected readonly liveStatus = this.liveUpdates.liveStatus;

  protected readonly authStatus = this.auth.authStatus;
  protected readonly identity = this.auth.currentUser;
  protected readonly failure = this.auth.error;
  protected readonly isExpired = computed(() => this.failure()?.kind === 'session-expired');

  private readonly statusLabels: Record<DocumentUploadStatus | DocumentProcessingStatus, string> = {
    uploading: 'Uploading',
    uploaded: 'Uploaded',
    failed: 'Failed',
    pending: 'Pending',
    extracting: 'Extracting',
    summarizing: 'Summarizing',
    completed: 'Completed',
  };

  private readonly statusClasses: Record<DocumentUploadStatus | DocumentProcessingStatus, string> =
    {
      uploading: 'bg-primary-soft text-primary',
      uploaded: 'bg-success-bg text-success',
      failed: 'bg-danger-bg text-danger',
      pending: 'bg-warning-bg text-warning',
      extracting: 'bg-primary-soft text-primary',
      summarizing: 'bg-primary-soft text-primary',
      completed: 'bg-success-bg text-success',
    };

  constructor() {
    let previous = this.auth.error();
    effect(() => {
      const failure = this.auth.error();
      const arrived = failure !== previous;
      previous = failure;
      if (arrived && failure !== null) {
        if (failure.kind === 'session-expired') {
          this.notifications.warning(failure.message);
        } else {
          this.notifications.danger(failure.message);
        }
      }
    });
  }

  ngAfterViewInit(): void {
    this.heading()?.nativeElement.focus();
    this.loadDocuments();
  }

  protected loadDocuments(): void {
    this.isLoading.set(true);
    this.error.set(null);

    this.documentsService
      .refresh()
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: () => this.isLoading.set(false),
        error: (error: unknown) => {
          this.isLoading.set(false);
          this.error.set(
            isDocumentError(error) ? error.message : 'Cannot load documents. Please try again.',
          );
        },
      });
  }

  protected retryLoad(): void {
    this.loadDocuments();
  }

  protected liveStatusLabel(status: LiveUpdateStatus): string {
    return LIVE_STATUS_LABELS[status];
  }

  protected liveStatusDotClass(status: LiveUpdateStatus): string {
    return LIVE_STATUS_DOT_CLASSES[status];
  }

  protected formatFileSize(bytes: number): string {
    if (bytes < 1024) {
      return `${bytes} B`;
    }
    if (bytes < 1024 * 1024) {
      return `${(bytes / 1024).toFixed(1)} KB`;
    }
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  }

  protected formatDate(dateString: string): string {
    const date = new Date(dateString);
    return Number.isNaN(date.getTime())
      ? dateString
      : date.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
  }

  protected getStatusLabel(status: DocumentUploadStatus | DocumentProcessingStatus): string {
    return this.statusLabels[status] ?? status;
  }

  protected getStatusClass(status: DocumentUploadStatus | DocumentProcessingStatus): string {
    return this.statusClasses[status] ?? 'bg-surface-muted text-muted';
  }

  protected isPdf(document: DocumentMetadata): boolean {
    return (
      document.mime_type === 'application/pdf' || document.file_extension.toLowerCase() === '.pdf'
    );
  }

  protected getProcessingNote(document: DocumentMetadata): string | null {
    if (!this.isPdf(document) && document.processing_status === 'pending') {
      return 'Processing not available for this format in Phase 1.';
    }
    if (document.processing_error?.category === 'upload') {
      return document.processing_error.message;
    }
    if (document.processing_status === 'failed' && document.processing_error) {
      return `Processing failed: ${document.processing_error.message}`;
    }
    return null;
  }
}
