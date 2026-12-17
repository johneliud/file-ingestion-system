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

export type DocumentErrorKind =
  | 'request'
  | 'session-expired'
  | 'forbidden'
  | 'too-large'
  | 'unsupported'
  | 'invalid-content'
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
} as const;

export function isDocumentError(value: unknown): value is DocumentError {
  if (typeof value !== 'object' || value === null) {
    return false;
  }
  const { kind, message } = value as Partial<DocumentError>;
  return typeof kind === 'string' && typeof message === 'string';
}
