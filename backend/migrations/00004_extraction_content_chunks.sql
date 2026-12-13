-- +goose Up
ALTER TABLE document_contents
    ADD COLUMN extractor VARCHAR(64) NOT NULL,
    ADD COLUMN page_count INTEGER NOT NULL,
    ADD COLUMN chunk_count INTEGER NOT NULL,
    ADD COLUMN character_count INTEGER NOT NULL,
    DROP COLUMN extracted_text,
    DROP COLUMN summary,
    DROP COLUMN source_references;

ALTER TABLE document_contents
    ADD CONSTRAINT document_contents_page_count_check CHECK (page_count > 0),
    ADD CONSTRAINT document_contents_chunk_count_check CHECK (chunk_count >= 0),
    ADD CONSTRAINT document_contents_character_count_check CHECK (character_count >= 0);

CREATE TABLE document_content_chunks (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    document_id UUID NOT NULL,
    chunk_index INTEGER NOT NULL,
    page_number INTEGER NULL,
    text TEXT NOT NULL,
    character_count INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT document_content_chunks_document_id_chunk_index_key UNIQUE (document_id, chunk_index),
    CONSTRAINT document_content_chunks_document_id_fkey
        FOREIGN KEY (document_id) REFERENCES documents (id) ON DELETE RESTRICT,
    CONSTRAINT document_content_chunks_chunk_index_check CHECK (chunk_index >= 1),
    CONSTRAINT document_content_chunks_character_count_check CHECK (character_count >= 0)
);

-- +goose Down
DROP TABLE document_content_chunks;

ALTER TABLE document_contents
    DROP CONSTRAINT document_contents_character_count_check,
    DROP CONSTRAINT document_contents_chunk_count_check,
    DROP CONSTRAINT document_contents_page_count_check;

ALTER TABLE document_contents
    DROP COLUMN extractor,
    DROP COLUMN page_count,
    DROP COLUMN chunk_count,
    DROP COLUMN character_count,
    ADD COLUMN extracted_text TEXT NOT NULL,
    ADD COLUMN summary TEXT NOT NULL,
    ADD COLUMN source_references JSONB NULL;