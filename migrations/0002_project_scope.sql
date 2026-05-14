-- Scope files and chunks to a project_root so a single database can hold
-- many independently-indexed codebases. project_root is the absolute path
-- the caller passed to index_codebase and is used as the primary key on
-- subsequent searches.

CREATE TABLE projects (
    root        TEXT PRIMARY KEY,
    indexed_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Drop the constraints we're replacing before touching their underlying
-- columns. The old chunks→files FK uses the implicit name
-- chunks_file_path_fkey (Postgres convention: <table>_<column>_fkey).
ALTER TABLE chunks DROP CONSTRAINT chunks_file_path_fkey;
DROP INDEX chunks_file_path_idx;
ALTER TABLE files  DROP CONSTRAINT files_pkey;

-- Add project_root. NOT NULL DEFAULT '' makes the migration safe on tables
-- with existing data; we drop the default afterwards so future inserts must
-- be explicit.
ALTER TABLE files  ADD COLUMN project_root TEXT NOT NULL DEFAULT '';
ALTER TABLE files  ALTER COLUMN project_root DROP DEFAULT;
ALTER TABLE chunks ADD COLUMN project_root TEXT NOT NULL DEFAULT '';
ALTER TABLE chunks ALTER COLUMN project_root DROP DEFAULT;

-- New keys and the project FK.
ALTER TABLE files  ADD PRIMARY KEY (project_root, path);
ALTER TABLE files
    ADD CONSTRAINT files_project_root_fkey
    FOREIGN KEY (project_root) REFERENCES projects(root) ON DELETE CASCADE;
ALTER TABLE chunks
    ADD CONSTRAINT chunks_file_fkey
    FOREIGN KEY (project_root, file_path)
    REFERENCES files(project_root, path) ON DELETE CASCADE;

CREATE INDEX chunks_file_idx ON chunks (project_root, file_path);
