-- Per-file embedding context: the package/module clause and import block,
-- extracted once per file. It is prepended to every chunk's embedding input
-- (and to rerank documents) so each chunk's vector reflects which package the
-- chunk lives in and what it imports — signal the chunk body alone loses.
ALTER TABLE files ADD COLUMN context TEXT NOT NULL DEFAULT '';
ALTER TABLE files ALTER COLUMN context DROP DEFAULT;

-- Existing chunk vectors were embedded without the preamble and are
-- inconsistent with the new scheme. Clearing files and chunks forces the
-- indexer to rebuild every project from disk on its next run; the projects
-- table is left intact so the roots are still known.
TRUNCATE files, chunks;
