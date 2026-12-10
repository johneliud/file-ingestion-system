-- +goose Up
ALTER TABLE documents
    ADD COLUMN upload_status VARCHAR(20) NOT NULL DEFAULT 'uploading',
    ADD COLUMN processing_status VARCHAR(20) NOT NULL DEFAULT 'pending',
    ADD COLUMN deletion_status VARCHAR(20) NOT NULL DEFAULT 'active';

UPDATE documents
SET upload_status = 'uploaded',
    processing_status = CASE status
        WHEN 'pending' THEN 'pending'
        WHEN 'processing' THEN 'extracting'
        WHEN 'completed' THEN 'completed'
        WHEN 'failed' THEN 'failed'
        WHEN 'deleting' THEN 'pending'
    END,
    deletion_status = CASE status
        WHEN 'deleting' THEN 'deleting'
        ELSE 'active'
    END;

ALTER TABLE documents
    ADD CONSTRAINT documents_upload_status_check
        CHECK (upload_status IN ('uploading', 'uploaded', 'failed')),
    ADD CONSTRAINT documents_processing_status_check
        CHECK (processing_status IN ('pending', 'extracting', 'summarizing', 'completed', 'failed')),
    ADD CONSTRAINT documents_deletion_status_check
        CHECK (deletion_status IN ('active', 'deleting'));

DROP INDEX documents_user_id_status_completed_at_idx;

CREATE INDEX documents_user_id_processing_status_completed_at_idx
    ON documents (user_id, processing_status, completed_at DESC);

ALTER TABLE documents DROP CONSTRAINT documents_status_check;

ALTER TABLE documents DROP COLUMN status;

-- +goose Down
ALTER TABLE documents
    ADD COLUMN status VARCHAR(20) NOT NULL DEFAULT 'pending';

UPDATE documents
SET status = CASE
    WHEN deletion_status = 'deleting' THEN 'deleting'
    WHEN upload_status = 'uploading' THEN 'pending'
    WHEN upload_status = 'failed' THEN 'failed'
    WHEN processing_status IN ('extracting', 'summarizing') THEN 'processing'
    WHEN processing_status = 'completed' THEN 'completed'
    WHEN processing_status = 'failed' THEN 'failed'
    ELSE 'pending'
END;

ALTER TABLE documents ADD CONSTRAINT documents_status_check
    CHECK (status IN ('pending', 'processing', 'completed', 'failed', 'deleting'));

DROP INDEX documents_user_id_processing_status_completed_at_idx;

CREATE INDEX documents_user_id_status_completed_at_idx
    ON documents (user_id, status, completed_at DESC);

ALTER TABLE documents
    DROP COLUMN deletion_status,
    DROP COLUMN processing_status,
    DROP COLUMN upload_status;