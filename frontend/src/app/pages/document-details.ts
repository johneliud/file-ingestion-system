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
import { ActivatedRoute, RouterLink } from '@angular/router';

import { NotificationsService } from '../notifications/notifications.service';
import { DocumentsService } from '../documents/documents.service';
import {
  DOCUMENT_MESSAGES,
  DocumentDeletionStatus,
  DocumentError,
  DocumentMetadata,
  DocumentProcessingStatus,
  DocumentUploadStatus,
  StageState,
  StageView,
  SummaryDownload,
  SummaryResponse,
  isDocumentError,
  isNewerDocument,
  isPdfDocument,
  pipelineFailed,
  processingStages,
} from '../documents/documents.models';

interface SummarySectionView {
  readonly key: string;
  readonly label: string;
  readonly kind: 'text' | 'list';
  readonly items: readonly string[];
  readonly emptyLabel: string;
}

@Component({
  selector: 'app-document-details',
  imports: [RouterLink],
  templateUrl: './document-details.html',
})
export class DocumentDetails implements AfterViewInit {
  private readonly documentsService = inject(DocumentsService);
  private readonly notifications = inject(NotificationsService);
  private readonly route = inject(ActivatedRoute);
  private readonly destroyRef = inject(DestroyRef);
  private readonly heading = viewChild<ElementRef<HTMLElement>>('detailsHeading');
  private readonly deleteDialog = viewChild<ElementRef<HTMLDialogElement>>('deleteDialog');

  private currentId: string | null = null;
  private summaryRequestedFor: string | null = null;

  protected readonly loadStatus = signal<'loading' | 'error' | 'ready'>('loading');
  private readonly loadedDocument = signal<DocumentMetadata | null>(null);
  protected readonly loadError = signal<DocumentError | null>(null);

  private readonly liveDocument = computed<DocumentMetadata | null>(() => {
    const id = this.currentId;
    if (id === null || id === '') {
      return null;
    }
    return this.documentsService.documents().find((document) => document.id === id) ?? null;
  });

  protected readonly document = computed<DocumentMetadata | null>(() => {
    const live = this.liveDocument();
    const loaded = this.loadedDocument();
    if (live === null) {
      return loaded;
    }
    if (loaded === null || isNewerDocument(live, loaded)) {
      return live;
    }
    return loaded;
  });

  protected readonly summary = signal<SummaryResponse | null>(null);
  protected readonly summaryStatus = signal<'idle' | 'loading' | 'ready' | 'missing' | 'error'>(
    'idle',
  );
  protected readonly summaryError = signal<DocumentError | null>(null);

  protected readonly downloadStatus = signal<'idle' | 'downloading' | 'error'>('idle');
  protected readonly downloadError = signal<DocumentError | null>(null);

  protected readonly deleteStatus = signal<'idle' | 'deleting' | 'error'>('idle');
  protected readonly deleteError = signal<DocumentError | null>(null);
  private readonly deletionAccepted = signal(false);

  protected readonly stages = computed<readonly StageView[]>(() => {
    const document = this.document();
    return document === null ? [] : processingStages(document);
  });

  protected readonly failed = computed(() => {
    const document = this.document();
    return document !== null && pipelineFailed(document);
  });

  protected readonly isDeleting = computed(
    () => this.deletionAccepted() || this.document()?.deletion_status === 'deleting',
  );
  protected readonly canDelete = computed(() => {
    const document = this.document();
    if (document === null || this.loadStatus() !== 'ready' || this.isDeleting()) {
      return false;
    }
    return document.upload_status === 'uploaded' || document.upload_status === 'failed';
  });
  protected readonly deleteBlocked = computed(() => {
    if (this.deleteStatus() === 'deleting') {
      return true;
    }
    const kind = this.deleteError()?.kind;
    return kind === 'not-found' || kind === 'session-expired';
  });
  protected readonly isCompleted = computed(
    () => this.document()?.processing_status === 'completed',
  );

  protected readonly summarySections = computed<readonly SummarySectionView[]>(() => {
    const content = this.summary()?.summary;
    if (content === undefined) {
      return [];
    }
    return [
      {
        key: 'overview',
        label: 'Overview',
        kind: 'text',
        items: content.overview.trim().length > 0 ? [content.overview] : [],
        emptyLabel: 'No overview was generated.',
      },
      {
        key: 'key-points',
        label: 'Key points',
        kind: 'list',
        items: content.key_points,
        emptyLabel: 'No key points were recorded.',
      },
      {
        key: 'important-findings',
        label: 'Important findings',
        kind: 'list',
        items: content.important_findings,
        emptyLabel: 'No important findings were recorded.',
      },
      {
        key: 'conclusions',
        label: 'Conclusions',
        kind: 'list',
        items: content.conclusions,
        emptyLabel: 'No conclusions were recorded.',
      },
      {
        key: 'notable-details',
        label: 'Notable details',
        kind: 'list',
        items: content.notable_details,
        emptyLabel: 'No notable details were recorded.',
      },
    ];
  });

  protected readonly summaryUnavailableReason = computed(() => {
    const document = this.document();
    if (document === null || document.processing_status === 'completed') {
      return null;
    }
    if (document.upload_status === 'failed') {
      return 'The upload did not complete, so there is no summary.';
    }
    if (document.processing_status === 'failed') {
      return 'Processing did not complete, so there is no summary.';
    }
    if (!isPdfDocument(document) && document.processing_status === 'pending') {
      return 'Processing is not available for this format in Phase 1.';
    }
    return 'A summary will appear once processing completes.';
  });

  protected readonly needsSignIn = computed(() =>
    [this.loadError(), this.summaryError(), this.downloadError(), this.deleteError()].some(
      (error) => error?.kind === 'session-expired',
    ),
  );

  protected readonly deleteErrorTitle = computed(() => {
    switch (this.deleteError()?.kind) {
      case 'not-found':
        return 'Document not found';
      case 'session-expired':
        return 'Your session has ended';
      default:
        return 'Could not delete this document';
    }
  });

  protected readonly loadErrorTitle = computed(() => {
    switch (this.loadError()?.kind) {
      case 'not-found':
        return 'Document not found';
      case 'session-expired':
        return 'Your session has ended';
      default:
        return 'Could not load this document';
    }
  });

  private readonly uploadLabels: Record<DocumentUploadStatus, string> = {
    uploading: 'Uploading',
    uploaded: 'Uploaded',
    failed: 'Failed',
  };

  private readonly processingLabels: Record<DocumentProcessingStatus, string> = {
    pending: 'Pending',
    extracting: 'Extracting',
    summarizing: 'Summarizing',
    completed: 'Completed',
    failed: 'Failed',
  };

  private readonly deletionLabels: Record<DocumentDeletionStatus, string> = {
    active: 'Active',
    deleting: 'Deleting',
  };

  private readonly pillClasses: Record<string, string> = {
    uploading: 'bg-primary-soft text-primary',
    extracting: 'bg-primary-soft text-primary',
    summarizing: 'bg-primary-soft text-primary',
    uploaded: 'bg-success-bg text-success-fg',
    completed: 'bg-success-bg text-success-fg',
    pending: 'bg-warning-bg text-warning-fg',
    deleting: 'bg-warning-bg text-warning-fg',
    failed: 'bg-danger-bg text-danger-fg',
    active: 'bg-surface-muted text-muted',
  };

  private readonly stageStateLabels: Record<StageState, string> = {
    complete: 'Done',
    active: 'In progress',
    pending: 'Pending',
    failed: 'Failed',
    stopped: 'Stopped',
  };

  private readonly stageDotClasses: Record<StageState, string> = {
    complete: 'bg-success',
    active: 'bg-primary',
    pending: 'border border-line bg-surface',
    failed: 'bg-danger',
    stopped: 'bg-surface-muted',
  };

  constructor() {
    this.route.paramMap.pipe(takeUntilDestroyed(this.destroyRef)).subscribe((params) => {
      const id = params.get('id') ?? '';
      if (id !== this.currentId) {
        this.currentId = id;
        this.load(id);
      }
    });

    effect(() => {
      const document = this.document();
      if (document === null || document.processing_status !== 'completed') {
        return;
      }
      if (this.summaryRequestedFor === document.id) {
        return;
      }
      this.loadSummary(document.id);
    });

    effect(() => {
      if (this.isDeleting()) {
        this.closeDialogElement();
      }
    });
  }

  ngAfterViewInit(): void {
    this.focusHeading();
  }

  protected retryLoad(): void {
    const id = this.document()?.id ?? this.route.snapshot.paramMap.get('id') ?? '';
    this.load(id);
  }

  protected retrySummary(): void {
    const id = this.document()?.id ?? '';
    this.loadSummary(id);
  }

  protected openDeleteDialog(): void {
    if (!this.canDelete() || this.deleteBlocked()) {
      return;
    }
    const dialog = this.deleteDialog()?.nativeElement;
    if (dialog !== undefined && !dialog.open) {
      dialog.showModal();
    }
  }

  protected onDeleteDialogClose(): void {
    const dialog = this.deleteDialog()?.nativeElement;
    if (dialog === undefined) {
      return;
    }
    const outcome = dialog.returnValue;
    dialog.returnValue = '';
    if (outcome === 'confirm') {
      this.deleteDocument();
    }
  }

  protected deleteDocument(): void {
    const document = this.document();
    if (document === null || !this.canDelete() || this.deleteBlocked()) {
      return;
    }

    const id = document.id;
    this.deleteStatus.set('deleting');
    this.deleteError.set(null);

    this.documentsService
      .deleteDocument(id)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: () => this.handleDeleteAccepted(id),
        error: (error: unknown) => {
          if (this.currentId !== id) {
            return;
          }
          const failure = asDocumentError(error, DOCUMENT_MESSAGES.server);
          this.deleteStatus.set('error');
          this.deleteError.set(failure);
          if (failure.kind === 'not-found' || failure.kind === 'session-expired') {
            this.focusHeading();
          }
        },
      });
  }

  protected download(): void {
    const document = this.document();
    if (
      document === null ||
      this.summaryStatus() !== 'ready' ||
      this.downloadStatus() === 'downloading'
    ) {
      return;
    }

    this.downloadStatus.set('downloading');
    this.downloadError.set(null);

    this.documentsService
      .downloadSummary(document.id)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (download) => this.saveSummary(download),
        error: (error: unknown) => {
          this.downloadStatus.set('error');
          this.downloadError.set(asDocumentError(error, DOCUMENT_MESSAGES.downloadFallback));
        },
      });
  }

  protected uploadLabel(document: DocumentMetadata): string {
    return this.uploadLabels[document.upload_status];
  }

  protected processingLabel(document: DocumentMetadata): string {
    return this.processingLabels[document.processing_status];
  }

  protected deletionLabel(document: DocumentMetadata): string {
    return this.deletionLabels[document.deletion_status];
  }

  protected pillClass(status: string): string {
    return this.pillClasses[status] ?? 'bg-surface-muted text-muted';
  }

  protected stageStateLabel(state: StageState): string {
    return this.stageStateLabels[state];
  }

  protected stageDotClass(state: StageState): string {
    return this.stageDotClasses[state];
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

  protected formatDate(dateString: string | null): string {
    if (dateString === null) {
      return 'Not completed yet';
    }
    const date = new Date(dateString);
    return Number.isNaN(date.getTime())
      ? dateString
      : date.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
  }

  private load(id: string): void {
    this.closeDialogElement();
    this.loadStatus.set('loading');
    this.loadError.set(null);
    this.loadedDocument.set(null);
    this.summary.set(null);
    this.summaryStatus.set('idle');
    this.summaryError.set(null);
    this.downloadStatus.set('idle');
    this.downloadError.set(null);
    this.deleteStatus.set('idle');
    this.deleteError.set(null);
    this.deletionAccepted.set(false);
    this.summaryRequestedFor = null;

    if (id === '') {
      this.loadStatus.set('error');
      this.loadError.set({ kind: 'not-found', message: DOCUMENT_MESSAGES.notFound });
      return;
    }

    this.documentsService
      .getDocument(id)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (document) => {
          this.loadedDocument.set(document);
          this.loadStatus.set('ready');
          this.focusHeading();
        },
        error: (error: unknown) => {
          this.loadStatus.set('error');
          this.loadError.set(asDocumentError(error, DOCUMENT_MESSAGES.unreadableResponse));
          this.focusHeading();
        },
      });
  }

  private loadSummary(id: string): void {
    this.summaryRequestedFor = id;
    this.summaryStatus.set('loading');
    this.summaryError.set(null);

    this.documentsService
      .getSummary(id)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (summary) => {
          this.summary.set(summary);
          this.summaryStatus.set('ready');
        },
        error: (error: unknown) => {
          const failure = asDocumentError(error, DOCUMENT_MESSAGES.unreadableResponse);
          this.summaryError.set(failure);
          this.summaryStatus.set(failure.kind === 'summary-not-found' ? 'missing' : 'error');
        },
      });
  }

  private saveSummary(download: SummaryDownload): void {
    const url = URL.createObjectURL(download.blob);
    const anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = download.filename;
    anchor.rel = 'noopener';
    anchor.click();
    URL.revokeObjectURL(url);
    this.downloadStatus.set('idle');
    this.notifications.success('Summary downloaded.');
  }

  private handleDeleteAccepted(id: string): void {
    if (this.currentId !== id) {
      return;
    }
    this.notifications.success(DOCUMENT_MESSAGES.deleteAccepted);
    this.documentsService
      .refresh()
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({ error: () => undefined });

    this.documentsService
      .getDocument(id)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (updated) => {
          if (this.currentId !== id) {
            return;
          }
          this.loadedDocument.set(updated);
          this.deletionAccepted.set(false);
          this.deleteStatus.set('idle');
          this.focusHeading();
        },
        error: (error: unknown) => {
          if (this.currentId !== id) {
            return;
          }
          const failure = asDocumentError(error, DOCUMENT_MESSAGES.unreadableResponse);
          this.deleteStatus.set('idle');
          if (failure.kind === 'not-found') {
            this.loadedDocument.set(null);
            this.loadError.set(failure);
            this.loadStatus.set('error');
          } else if (failure.kind === 'session-expired') {
            this.deleteError.set(failure);
          } else {
            this.deletionAccepted.set(true);
          }
          this.focusHeading();
        },
      });
  }

  private closeDialogElement(): void {
    const dialog = this.deleteDialog()?.nativeElement;
    if (dialog !== undefined && dialog.open) {
      dialog.returnValue = '';
      dialog.close();
    }
  }

  private focusHeading(): void {
    this.heading()?.nativeElement.focus();
  }
}

function asDocumentError(error: unknown, fallbackMessage: string): DocumentError {
  return isDocumentError(error) ? error : { kind: 'contract', message: fallbackMessage };
}
