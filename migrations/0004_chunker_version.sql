-- Per-file chunker version. The chunker exposes a current version per
-- language; the indexer stores the version that produced each file's chunks
-- and re-processes any file whose stored value is below the current one.
-- This lets us tweak chunker logic for a single language (e.g. TS) and have
-- only those files re-chunked + re-embedded on the next index run, without
-- a TRUNCATE that would force every project to re-embed from scratch.

ALTER TABLE files ADD COLUMN chunker_version INTEGER NOT NULL DEFAULT 0;
ALTER TABLE files ALTER COLUMN chunker_version DROP DEFAULT;
