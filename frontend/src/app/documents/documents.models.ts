export type DocumentUploadStatus = 'uploading' | 'uploaded' | 'failed';
export type DocumentProcessingStatus =
  'pending' | 'extracting' | 'summarizing' | 'completed' | 'failed';
export type DocumentDeletionStatus = 'active' | 'deleting';

export interface DocumentProcessingError {
  readonly category: 'upload' | 'processing';
  readonly message: string;
}

export interface DocumentMetadata {
  readonly id: string;
  readonly original_filename: string;
  readonly mime_type: string;
  readonly file_extension: string;
  readonly file_size_bytes: number;
  readonly sha256: string;
  readonly upload_status: DocumentUploadStatus;
  readonly processing_status: DocumentProcessingStatus;
  readonly processing_error: DocumentProcessingError | null;
  readonly deletion_status: DocumentDeletionStatus;
  readonly completed_at: string | null;
  readonly created_at: string;
  readonly updated_at: string;
}

export interface DocumentListResponse {
  readonly documents: readonly DocumentMetadata[];
}

export interface DocumentSummaryContent {
  readonly overview: string;
  readonly key_points: readonly string[];
  readonly important_findings: readonly string[];
  readonly conclusions: readonly string[];
  readonly notable_details: readonly string[];
}

export interface SummaryResponse {
  readonly document_id: string;
  readonly summary: DocumentSummaryContent;
  readonly created_at: string;
  readonly updated_at: string;
}

export interface SummaryDownload {
  readonly blob: Blob;
  readonly filename: string;
}

export type StageKey = 'uploading' | 'extracting' | 'summarizing' | 'completed';

export type StageState = 'complete' | 'active' | 'pending' | 'failed' | 'stopped';

export interface StageView {
  readonly key: StageKey;
  readonly label: string;
  readonly state: StageState;
}

export type DocumentErrorKind =
  | 'request'
  | 'session-expired'
  | 'forbidden'
  | 'too-large'
  | 'unsupported'
  | 'invalid-content'
  | 'not-found'
  | 'summary-not-found'
  | 'server'
  | 'network'
  | 'contract';

export interface DocumentError {
  readonly kind: DocumentErrorKind;
  readonly message: string;
}

export const DOCUMENT_MESSAGES = {
  request: 'The upload request was invalid. Choose one PDF and try again.',
  forbidden: 'We could not verify your request. Refresh the page and try again.',
  tooLarge: 'This file is larger than 25 MB. Choose a smaller PDF.',
  unsupported: 'Only PDF files are supported. Choose a PDF and try again.',
  invalidContent: 'This PDF is empty or invalid. Choose a valid PDF and try again.',
  server: 'The server could not complete the request. Please try again later.',
  network: 'Cannot reach the server. Check your connection and try again.',
  unreadableResponse: 'The server answered with a response the application cannot read.',
  notFound: 'This document could not be found, or it is no longer available to you.',
  summaryNotFound: 'No summary is available for this document yet.',
  downloadFallback: 'The summary could not be downloaded. Please try again.',
} as const;

export function isDocumentError(value: unknown): value is DocumentError {
  if (typeof value !== 'object' || value === null) {
    return false;
  }
  const { kind, message } = value as Partial<DocumentError>;
  return typeof kind === 'string' && typeof message === 'string';
}

/** Maps backend upload and processing state onto the approved pipeline stages without inventing progress. */
export function processingStages(document: DocumentMetadata): StageView[] {
  const uploaded = document.upload_status === 'uploaded';
  const uploadFailed = document.upload_status === 'failed';
  const processingFailed = document.processing_status === 'failed';
  const stopped = uploadFailed || processingFailed;

  const uploadState: StageState = uploadFailed ? 'failed' : uploaded ? 'complete' : 'active';

  const reaching = (
    activeWhen: DocumentProcessingStatus[],
    doneWhen: DocumentProcessingStatus[],
  ): StageState => {
    if (!uploaded) {
      return stopped ? 'stopped' : 'pending';
    }
    if (processingFailed) {
      return 'stopped';
    }
    if (activeWhen.includes(document.processing_status)) {
      return 'active';
    }
    return doneWhen.includes(document.processing_status) ? 'complete' : 'pending';
  };

  const completedState: StageState =
    uploaded && document.processing_status === 'completed'
      ? 'complete'
      : stopped
        ? 'stopped'
        : 'pending';

  return [
    { key: 'uploading', label: 'Uploading', state: uploadState },
    {
      key: 'extracting',
      label: 'Extracting',
      state: reaching(['extracting'], ['summarizing', 'completed']),
    },
    { key: 'summarizing', label: 'Summarizing', state: reaching(['summarizing'], ['completed']) },
    { key: 'completed', label: 'Completed', state: completedState },
  ];
}

/** True when the backend reports the upload or the processing lifecycle reached a failed terminal state. */
export function pipelineFailed(document: DocumentMetadata): boolean {
  return document.upload_status === 'failed' || document.processing_status === 'failed';
}

export function isPdfDocument(document: DocumentMetadata): boolean {
  return (
    document.mime_type === 'application/pdf' || document.file_extension.toLowerCase() === '.pdf'
  );
}
