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
  deleteUploadInProgress: 'This document is still uploading and cannot be deleted yet.',
  deleteAccepted: 'Document scheduled for deletion.',
} as const;

/** Reads one streamed event payload, or null when it is not the safe document view. */
export function parseDocumentEvent(data: string): DocumentMetadata | null {
  let payload: unknown;
  try {
    payload = JSON.parse(data) as unknown;
  } catch {
    return null;
  }
  if (!isRecord(payload)) {
    return null;
  }

  const id = readString(payload, 'id');
  const filename = readString(payload, 'original_filename');
  const mimeType = readString(payload, 'mime_type');
  const extension = readString(payload, 'file_extension');
  const sha256 = readString(payload, 'sha256');
  const uploadStatus = readStatus(payload, 'upload_status', UPLOAD_STATUSES);
  const processingStatus = readStatus(payload, 'processing_status', PROCESSING_STATUSES);
  const deletionStatus = readStatus(payload, 'deletion_status', DELETION_STATUSES);
  const createdAt = readString(payload, 'created_at');
  const updatedAt = readString(payload, 'updated_at');
  const size = readNumber(payload, 'file_size_bytes');
  const completedAt = readNullableString(payload, 'completed_at');
  const processingError = readProcessingError(payload['processing_error']);

  if (
    id === null ||
    filename === null ||
    mimeType === null ||
    extension === null ||
    sha256 === null ||
    uploadStatus === null ||
    processingStatus === null ||
    deletionStatus === null ||
    createdAt === null ||
    updatedAt === null ||
    size === null ||
    completedAt === undefined ||
    processingError === undefined
  ) {
    return null;
  }

  return {
    id,
    original_filename: filename,
    mime_type: mimeType,
    file_extension: extension,
    file_size_bytes: size,
    sha256,
    upload_status: uploadStatus,
    processing_status: processingStatus,
    processing_error: processingError,
    deletion_status: deletionStatus,
    completed_at: completedAt,
    created_at: createdAt,
    updated_at: updatedAt,
  };
}

/** True when a streamed document carries state newer than the state already held. */
export function isNewerDocument(candidate: DocumentMetadata, held: DocumentMetadata): boolean {
  const candidateTime = Date.parse(candidate.updated_at);
  const heldTime = Date.parse(held.updated_at);
  if (Number.isNaN(candidateTime)) {
    return false;
  }
  if (Number.isNaN(heldTime)) {
    return true;
  }
  return candidateTime > heldTime;
}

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

const UPLOAD_STATUSES: readonly DocumentUploadStatus[] = ['uploading', 'uploaded', 'failed'];
const PROCESSING_STATUSES: readonly DocumentProcessingStatus[] = [
  'pending',
  'extracting',
  'summarizing',
  'completed',
  'failed',
];
const DELETION_STATUSES: readonly DocumentDeletionStatus[] = ['active', 'deleting'];

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function readString(source: Record<string, unknown>, key: string): string | null {
  const value = source[key];
  return typeof value === 'string' ? value : null;
}

function readNullableString(
  source: Record<string, unknown>,
  key: string,
): string | null | undefined {
  const value = source[key];
  if (value === null) {
    return null;
  }
  return typeof value === 'string' ? value : undefined;
}

function readNumber(source: Record<string, unknown>, key: string): number | null {
  const value = source[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function readStatus<T extends string>(
  source: Record<string, unknown>,
  key: string,
  allowed: readonly T[],
): T | null {
  const value = source[key];
  return typeof value === 'string' && allowed.includes(value as T) ? (value as T) : null;
}

function readProcessingError(value: unknown): DocumentProcessingError | null | undefined {
  if (value === null || value === undefined) {
    return null;
  }
  if (!isRecord(value)) {
    return undefined;
  }
  const category = value['category'];
  const message = value['message'];
  if (
    typeof category !== 'string' ||
    (category !== 'upload' && category !== 'processing') ||
    typeof message !== 'string'
  ) {
    return undefined;
  }
  return { category, message };
}
