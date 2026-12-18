import {
  DocumentMetadata,
  DocumentProcessingStatus,
  DocumentUploadStatus,
  isPdfDocument,
  pipelineFailed,
  processingStages,
} from './documents.models';

const BASE: DocumentMetadata = {
  id: 'f37f7a5f-33f3-4e91-a59b-e5a41b0f84a5',
  original_filename: 'report.pdf',
  mime_type: 'application/pdf',
  file_extension: '.pdf',
  file_size_bytes: 128,
  sha256: 'a'.repeat(64),
  upload_status: 'uploaded',
  processing_status: 'completed',
  processing_error: null,
  deletion_status: 'active',
  completed_at: '2026-12-17T12:00:00Z',
  created_at: '2026-12-17T10:00:00Z',
  updated_at: '2026-12-17T12:00:00Z',
};

function document(overrides: Partial<DocumentMetadata>): DocumentMetadata {
  return { ...BASE, ...overrides };
}

describe('document lifecycle mappers', () => {
  it('marks every stage complete for an uploaded and completed PDF', () => {
    const stages = processingStages(document({}));
    expect(stages.map((stage) => stage.state)).toEqual([
      'complete',
      'complete',
      'complete',
      'complete',
    ]);
    expect(pipelineFailed(document({}))).toBe(false);
  });

  it('shows uploading as the active stage while the upload is in flight', () => {
    const stages = processingStages(
      document({ upload_status: 'uploading', processing_status: 'pending', completed_at: null }),
    );
    expect(stages.map((stage) => stage.state)).toEqual(['active', 'pending', 'pending', 'pending']);
  });

  it('marks extraction active while extracting and keeps later stages pending', () => {
    const stages = processingStages(
      document({ processing_status: 'extracting', completed_at: null }),
    );
    expect(stages.map((stage) => stage.state)).toEqual([
      'complete',
      'active',
      'pending',
      'pending',
    ]);
  });

  it('marks summarization active once extraction and summarization are in progress', () => {
    const stages = processingStages(
      document({ processing_status: 'summarizing', completed_at: null }),
    );
    expect(stages.map((stage) => stage.state)).toEqual([
      'complete',
      'complete',
      'active',
      'pending',
    ]);
  });

  it('marks the upload stage failed and stops the pipeline for a failed upload', () => {
    const target = document({
      upload_status: 'failed',
      processing_status: 'pending',
      processing_error: { category: 'upload', message: 'The file upload did not complete.' },
      completed_at: null,
    });
    const stages = processingStages(target);
    expect(stages[0].state).toBe('failed');
    expect(stages.slice(1).map((stage) => stage.state)).toEqual(['stopped', 'stopped', 'stopped']);
    expect(pipelineFailed(target)).toBe(true);
  });

  it('keeps upload complete and stops the processing stages for a failed processing job', () => {
    const target = document({
      processing_status: 'failed',
      processing_error: { category: 'processing', message: 'The document could not be processed.' },
      completed_at: null,
    });
    const stages = processingStages(target);
    expect(stages[0].state).toBe('complete');
    expect(stages.slice(1).map((stage) => stage.state)).toEqual(['stopped', 'stopped', 'stopped']);
    expect(pipelineFailed(target)).toBe(true);
  });

  it('keeps the uploaded processing stages pending for a non-PDF pending document', () => {
    const target = document({
      original_filename: 'notes.txt',
      mime_type: 'text/plain',
      file_extension: '.txt',
      processing_status: 'pending',
      completed_at: null,
    });
    const stages = processingStages(target);
    expect(stages.map((stage) => stage.state)).toEqual([
      'complete',
      'pending',
      'pending',
      'pending',
    ]);
    expect(isPdfDocument(target)).toBe(false);
  });

  it.each<[DocumentUploadStatus, DocumentProcessingStatus]>([
    ['uploading', 'pending'],
    ['uploaded', 'extracting'],
    ['uploaded', 'summarizing'],
    ['uploaded', 'completed'],
    ['failed', 'pending'],
  ])('never emits a percentage or timer for %s / %s', (upload_status, processing_status) => {
    const serialized = JSON.stringify(
      processingStages(document({ upload_status, processing_status, completed_at: null })),
    );
    expect(serialized).not.toMatch(/%/);
    expect(serialized).not.toMatch(/second|minute|timer|remaining/i);
  });

  it('recognises PDF documents by media type or extension', () => {
    expect(isPdfDocument(document({}))).toBe(true);
    expect(
      isPdfDocument(document({ mime_type: 'application/octet-stream', file_extension: '.PDF' })),
    ).toBe(true);
    expect(isPdfDocument(document({ mime_type: 'text/plain', file_extension: '.txt' }))).toBe(
      false,
    );
  });
});
