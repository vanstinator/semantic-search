CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE files (
    path        TEXT PRIMARY KEY,
    sha256      TEXT NOT NULL,
    language    TEXT NOT NULL,
    byte_size   BIGINT NOT NULL,
    indexed_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE chunks (
    id              BIGSERIAL PRIMARY KEY,
    file_path       TEXT NOT NULL REFERENCES files(path) ON DELETE CASCADE,
    kind            TEXT NOT NULL,
    symbol          TEXT,
    start_line      INTEGER NOT NULL,
    end_line        INTEGER NOT NULL,
    start_byte      INTEGER NOT NULL,
    end_byte        INTEGER NOT NULL,
    content         TEXT NOT NULL,
    content_sha256  TEXT NOT NULL,
    embedding       VECTOR(1024) NOT NULL,
    embedding_model TEXT NOT NULL
);

CREATE INDEX chunks_file_path_idx ON chunks (file_path);
CREATE INDEX chunks_embedding_idx ON chunks USING hnsw (embedding vector_cosine_ops);
