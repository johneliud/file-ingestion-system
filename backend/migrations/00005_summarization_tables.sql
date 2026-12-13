-- +goose Up
CREATE TABLE document_summaries (
    document_id UUID PRIMARY KEY,
    summary_jsonb JSONB NOT NULL,
    provider VARCHAR(64) NOT NULL,
    model VARCHAR(128) NOT NULL,
    input_tokens INTEGER NULL,
    output_tokens INTEGER NULL,
    total_tokens INTEGER NULL,
    generation_duration_ms BIGINT NOT NULL,
    status VARCHAR(20) NOT NULL,
    error_message TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT document_summaries_document_id_fkey
        FOREIGN KEY (document_id) REFERENCES documents (id) ON DELETE RESTRICT,
    CONSTRAINT document_summaries_status_check CHECK (
        status IN ('completed', 'failed')
    )
);

CREATE TABLE summarization_runs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    document_id UUID NOT NULL,
    processing_job_id UUID NOT NULL,
    attempt INTEGER NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'running',
    content_fingerprint TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at TIMESTAMPTZ NULL,
    error_message TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT summarization_runs_document_id_fkey
        FOREIGN KEY (document_id) REFERENCES documents (id) ON DELETE RESTRICT,
    CONSTRAINT summarization_runs_processing_job_id_key UNIQUE (processing_job_id),
    CONSTRAINT summarization_runs_processing_job_id_fkey
        FOREIGN KEY (processing_job_id) REFERENCES processing_jobs (id) ON DELETE RESTRICT,
    CONSTRAINT summarization_runs_status_check CHECK (
        status IN ('running', 'completed', 'failed')
    ),
    CONSTRAINT summarization_runs_attempt_check CHECK (attempt >= 1)
);

CREATE TABLE section_summaries (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    summarization_run_id UUID NOT NULL,
    section_index INTEGER NOT NULL,
    source_chunk_indices INTEGER[] NOT NULL,
    summary_text TEXT NOT NULL,
    input_tokens INTEGER NULL,
    output_tokens INTEGER NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT section_summaries_summarization_run_id_section_index_key UNIQUE (summarization_run_id, section_index),
    CONSTRAINT section_summaries_summarization_run_id_fkey
        FOREIGN KEY (summarization_run_id) REFERENCES summarization_runs (id) ON DELETE RESTRICT,
    CONSTRAINT section_summaries_section_index_check CHECK (section_index >= 1)
);

-- +goose Down
DROP TABLE section_summaries;
DROP TABLE summarization_runs;
DROP TABLE document_summaries;
