-- +goose Up
CREATE TABLE users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email VARCHAR(255) NOT NULL,
    password_hash TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ai_processing_notice_version TEXT NULL,
    ai_processing_notice_acknowledged_at TIMESTAMPTZ NULL,
    CONSTRAINT users_ai_processing_notice_pairing_check CHECK (
        (ai_processing_notice_version IS NULL
            AND ai_processing_notice_acknowledged_at IS NULL)
        OR
        (ai_processing_notice_version IS NOT NULL
            AND ai_processing_notice_acknowledged_at IS NOT NULL)
    )
);

CREATE UNIQUE INDEX users_email_lower_unique_idx ON users (LOWER(email));

CREATE TABLE sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL,
    token_hash TEXT NOT NULL,
    csrf_token_hash TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at TIMESTAMPTZ NULL,
    CONSTRAINT sessions_user_id_fkey
        FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX sessions_token_hash_unique_idx ON sessions (token_hash);
CREATE INDEX sessions_user_id_idx ON sessions (user_id);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

CREATE TABLE documents (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL,
    original_filename VARCHAR(255) NOT NULL,
    storage_key TEXT NOT NULL,
    mime_type VARCHAR(127) NOT NULL,
    file_extension VARCHAR(10) NOT NULL,
    file_size_bytes BIGINT NOT NULL,
    sha256 TEXT NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    completed_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT documents_user_id_fkey
        FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE RESTRICT,
    CONSTRAINT documents_storage_key_key UNIQUE (storage_key),
    CONSTRAINT documents_file_size_bytes_check CHECK (file_size_bytes > 0),
    CONSTRAINT documents_status_check CHECK (
        status IN ('pending', 'processing', 'completed', 'failed', 'deleting')
    )
);

CREATE INDEX documents_user_id_status_completed_at_idx
    ON documents (user_id, status, completed_at DESC);

CREATE TABLE document_contents (
    document_id UUID PRIMARY KEY,
    extracted_text TEXT NOT NULL,
    summary TEXT NOT NULL,
    source_references JSONB NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT document_contents_document_id_fkey
        FOREIGN KEY (document_id) REFERENCES documents (id) ON DELETE RESTRICT
);

CREATE TABLE processing_jobs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    document_id UUID NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'queued',
    attempts INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 3,
    available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    lease_expires_at TIMESTAMPTZ NULL,
    lease_token UUID NULL,
    last_error TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT processing_jobs_document_id_key UNIQUE (document_id),
    CONSTRAINT processing_jobs_document_id_fkey
        FOREIGN KEY (document_id) REFERENCES documents (id) ON DELETE RESTRICT,
    CONSTRAINT processing_jobs_status_check CHECK (
        status IN ('queued', 'running', 'completed', 'failed')
    ),
    CONSTRAINT processing_jobs_attempts_check CHECK (attempts >= 0),
    CONSTRAINT processing_jobs_max_attempts_check CHECK (max_attempts > 0),
    CONSTRAINT processing_jobs_attempt_boundary_check CHECK (attempts <= max_attempts)
);

CREATE INDEX processing_jobs_queued_available_at_idx
    ON processing_jobs (available_at) WHERE status = 'queued';
CREATE INDEX processing_jobs_running_lease_expires_at_idx
    ON processing_jobs (lease_expires_at) WHERE status = 'running';

CREATE TABLE document_cleanup_jobs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    document_id UUID NOT NULL,
    storage_key TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error TEXT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'queued',
    lease_expires_at TIMESTAMPTZ NULL,
    lease_token UUID NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT document_cleanup_jobs_document_id_key UNIQUE (document_id),
    CONSTRAINT document_cleanup_jobs_document_id_fkey
        FOREIGN KEY (document_id) REFERENCES documents (id) ON DELETE RESTRICT,
    CONSTRAINT document_cleanup_jobs_status_check CHECK (
        status IN ('queued', 'running')
    ),
    CONSTRAINT document_cleanup_jobs_attempts_check CHECK (attempts >= 0)
);

CREATE INDEX document_cleanup_jobs_queued_available_at_idx
    ON document_cleanup_jobs (available_at) WHERE status = 'queued';
CREATE INDEX document_cleanup_jobs_running_lease_expires_at_idx
    ON document_cleanup_jobs (lease_expires_at) WHERE status = 'running';

-- +goose Down
DROP TABLE document_cleanup_jobs;
DROP TABLE processing_jobs;
DROP TABLE document_contents;
DROP TABLE documents;
DROP TABLE sessions;
DROP TABLE users;
