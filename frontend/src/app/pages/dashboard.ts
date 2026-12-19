import {
  AfterViewInit,
  Component,
  DestroyRef,
  ElementRef,
  computed,
  effect,
  inject,
  signal,
  viewChild,
} from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';

import { AuthService } from '../auth/auth.service';
import { DocumentUpload } from '../documents/document-upload';
import { DocumentsService } from '../documents/documents.service';
import { isDocumentError } from '../documents/documents.models';
import {
  LIVE_STATUS_DOT_CLASSES,
  LIVE_STATUS_LABELS,
  DocumentsLiveService,
  LiveUpdateStatus,
} from '../documents/documents-live.service';
import { NotificationsService } from '../notifications/notifications.service';

@Component({
  selector: 'app-dashboard',
  imports: [DocumentUpload, RouterLink],
  templateUrl: './dashboard.html',
})
export class Dashboard implements AfterViewInit {
  private readonly auth = inject(AuthService);
  private readonly notifications = inject(NotificationsService);
  private readonly documentsService = inject(DocumentsService);
  private readonly liveUpdates = inject(DocumentsLiveService);
  private readonly heading = viewChild<ElementRef<HTMLElement>>('dashboardHeading');
  private readonly destroyRef = inject(DestroyRef);

  protected readonly status = this.auth.authStatus;
  protected readonly identity = this.auth.currentUser;
  protected readonly failure = this.auth.error;
  protected readonly isExpired = computed(() => this.failure()?.kind === 'session-expired');

  protected readonly documents = this.documentsService.documents;
  protected readonly isLoadingDocuments = signal(false);
  protected readonly documentsError = signal<string | null>(null);
  protected readonly liveStatus = this.liveUpdates.liveStatus;

  protected readonly totalDocuments = computed(() => this.documents().length);
  protected readonly uploadedDocuments = computed(
    () => this.documents().filter((d) => d.upload_status === 'uploaded').length,
  );
  protected readonly pendingProcessing = computed(
    () => this.documents().filter((d) => d.processing_status === 'pending').length,
  );
  protected readonly processingDocuments = computed(
    () =>
      this.documents().filter(
        (d) => d.processing_status === 'extracting' || d.processing_status === 'summarizing',
      ).length,
  );
  protected readonly completedDocuments = computed(
    () => this.documents().filter((d) => d.processing_status === 'completed').length,
  );
  protected readonly failedDocuments = computed(
    () =>
      this.documents().filter(
        (d) => d.processing_status === 'failed' || d.upload_status === 'failed',
      ).length,
  );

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

  private loadDocuments(): void {
    this.isLoadingDocuments.set(true);
    this.documentsError.set(null);

    this.documentsService
      .refresh()
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: () => this.isLoadingDocuments.set(false),
        error: (error: unknown) => {
          this.isLoadingDocuments.set(false);
          this.documentsError.set(
            isDocumentError(error)
              ? error.message
              : 'Cannot load document overview. Please try again.',
          );
        },
      });
  }

  protected retryLoadDocuments(): void {
    this.loadDocuments();
  }

  protected liveStatusLabel(status: LiveUpdateStatus): string {
    return LIVE_STATUS_LABELS[status];
  }

  protected liveStatusDotClass(status: LiveUpdateStatus): string {
    return LIVE_STATUS_DOT_CLASSES[status];
  }
}
