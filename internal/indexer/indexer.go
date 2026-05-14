package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"

	"github.com/vanstinator/semantic-search/internal/chunker"
	"github.com/vanstinator/semantic-search/internal/walker"
)

// Indexer ties together file enumeration, chunking, embedding, and persistence
// for a single Postgres pool. Index and Search are both keyed by project_root
// so a single database can hold many independently-indexed codebases.
type Indexer struct {
	pool     *pgxpool.Pool
	embedder Embedder
}

func New(pool *pgxpool.Pool, embedder Embedder) *Indexer {
	return &Indexer{pool: pool, embedder: embedder}
}

// IndexResult summarizes a single Index run.
type IndexResult struct {
	ProjectRoot   string
	FilesScanned  int
	FilesChanged  int
	FilesSkipped  int
	FilesDeleted  int
	ChunksWritten int
}

// Hit is a single search result.
type Hit struct {
	ProjectRoot string
	FilePath    string
	Language    string
	Kind        string
	Symbol      string
	StartLine   int
	EndLine     int
	Score       float64
	Content     string
}

// embedBatchSize bounds how many chunks we hand the embedder at once. Voyage
// caps batches at 128; smaller batches give a more responsive failure mode.
const embedBatchSize = 64

// Index walks projectRoot, chunks each text file, embeds new/changed chunks,
// and writes them. Files unchanged since last index (matching sha256) are
// skipped. Files present in the database but no longer on disk are removed.
func (i *Indexer) Index(ctx context.Context, projectRoot string) (*IndexResult, error) {
	absRoot, err := resolveRoot(projectRoot)
	if err != nil {
		return nil, err
	}

	if _, err := i.pool.Exec(ctx, `
		INSERT INTO projects (root, indexed_at)
		VALUES ($1, now())
		ON CONFLICT (root) DO UPDATE SET indexed_at = now()
	`, absRoot); err != nil {
		return nil, fmt.Errorf("indexer: register project: %w", err)
	}

	files, err := walker.Walk(ctx, absRoot, walker.Options{})
	if err != nil {
		return nil, fmt.Errorf("indexer: walk: %w", err)
	}

	result := &IndexResult{ProjectRoot: absRoot, FilesScanned: len(files)}
	seen := make(map[string]bool, len(files))

	for _, f := range files {
		seen[f.RelPath] = true

		content, err := os.ReadFile(f.AbsPath)
		if err != nil {
			return result, fmt.Errorf("indexer: read %s: %w", f.RelPath, err)
		}
		hash := sha256Hex(content)

		var existing string
		err = i.pool.QueryRow(ctx,
			`SELECT sha256 FROM files WHERE project_root = $1 AND path = $2`,
			absRoot, f.RelPath,
		).Scan(&existing)
		if err == nil && existing == hash {
			result.FilesSkipped++
			continue
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return result, fmt.Errorf("indexer: lookup %s: %w", f.RelPath, err)
		}

		chunks, err := chunker.Split(f.Language, content)
		if err != nil {
			return result, fmt.Errorf("indexer: chunk %s: %w", f.RelPath, err)
		}

		embeddings, err := i.embedChunks(ctx, f.RelPath, chunks)
		if err != nil {
			return result, err
		}

		if err := i.writeFile(ctx, absRoot, f, hash, chunks, embeddings); err != nil {
			return result, fmt.Errorf("indexer: write %s: %w", f.RelPath, err)
		}
		result.FilesChanged++
		result.ChunksWritten += len(chunks)
	}

	deleted, err := i.pruneMissing(ctx, absRoot, seen)
	if err != nil {
		return result, fmt.Errorf("indexer: prune: %w", err)
	}
	result.FilesDeleted = deleted

	return result, nil
}

// Search embeds the query and returns the top-k chunks for the given project,
// ranked by cosine similarity.
func (i *Indexer) Search(ctx context.Context, projectRoot, query string, topK int) ([]Hit, error) {
	if topK <= 0 {
		topK = 10
	}
	absRoot, err := resolveRoot(projectRoot)
	if err != nil {
		return nil, err
	}

	embeddings, err := i.embedder.Embed(ctx, []string{query}, InputQuery)
	if err != nil {
		return nil, fmt.Errorf("indexer: embed query: %w", err)
	}
	if len(embeddings) != 1 {
		return nil, fmt.Errorf("indexer: embedder returned %d vectors for 1 query", len(embeddings))
	}
	qvec := pgvector.NewVector(embeddings[0])

	rows, err := i.pool.Query(ctx, `
		SELECT
			c.file_path,
			f.language,
			c.kind,
			COALESCE(c.symbol, ''),
			c.start_line,
			c.end_line,
			c.content,
			1 - (c.embedding <=> $1) AS score
		FROM chunks c
		JOIN files f ON f.project_root = c.project_root AND f.path = c.file_path
		WHERE c.project_root = $2
		ORDER BY c.embedding <=> $1
		LIMIT $3
	`, qvec, absRoot, topK)
	if err != nil {
		return nil, fmt.Errorf("indexer: search query: %w", err)
	}
	defer rows.Close()

	var hits []Hit
	for rows.Next() {
		h := Hit{ProjectRoot: absRoot}
		if err := rows.Scan(&h.FilePath, &h.Language, &h.Kind, &h.Symbol, &h.StartLine, &h.EndLine, &h.Content, &h.Score); err != nil {
			return nil, fmt.Errorf("indexer: scan hit: %w", err)
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// embedChunks builds the embedding-input strings for each chunk (with file +
// symbol context prepended) and embeds them in batches.
func (i *Indexer) embedChunks(ctx context.Context, relPath string, chunks []chunker.Chunk) ([][]float32, error) {
	if len(chunks) == 0 {
		return nil, nil
	}
	inputs := make([]string, len(chunks))
	for j, c := range chunks {
		inputs[j] = formatForEmbedding(relPath, c)
	}

	out := make([][]float32, 0, len(chunks))
	for start := 0; start < len(inputs); start += embedBatchSize {
		end := start + embedBatchSize
		if end > len(inputs) {
			end = len(inputs)
		}
		batch, err := i.embedder.Embed(ctx, inputs[start:end], InputDocument)
		if err != nil {
			return nil, fmt.Errorf("indexer: embed %s: %w", relPath, err)
		}
		if len(batch) != end-start {
			return nil, fmt.Errorf("indexer: embedder returned %d vectors for %d inputs", len(batch), end-start)
		}
		out = append(out, batch...)
	}
	return out, nil
}

// writeFile upserts the file row and replaces its chunks atomically.
func (i *Indexer) writeFile(ctx context.Context, projectRoot string, f walker.File, hash string, chunks []chunker.Chunk, embeddings [][]float32) error {
	return pgx.BeginFunc(ctx, i.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO files (project_root, path, sha256, language, byte_size, indexed_at)
			VALUES ($1, $2, $3, $4, $5, now())
			ON CONFLICT (project_root, path) DO UPDATE
				SET sha256     = EXCLUDED.sha256,
				    language   = EXCLUDED.language,
				    byte_size  = EXCLUDED.byte_size,
				    indexed_at = now()
		`, projectRoot, f.RelPath, hash, f.Language, f.SizeBytes); err != nil {
			return fmt.Errorf("upsert file: %w", err)
		}

		if _, err := tx.Exec(ctx,
			`DELETE FROM chunks WHERE project_root = $1 AND file_path = $2`,
			projectRoot, f.RelPath,
		); err != nil {
			return fmt.Errorf("delete old chunks: %w", err)
		}

		for j, c := range chunks {
			var symbol any
			if c.Symbol != "" {
				symbol = c.Symbol
			}
			contentHash := sha256Hex([]byte(c.Content))
			if _, err := tx.Exec(ctx, `
				INSERT INTO chunks (
					project_root, file_path,
					kind, symbol,
					start_line, end_line, start_byte, end_byte,
					content, content_sha256,
					embedding, embedding_model
				) VALUES (
					$1, $2,
					$3, $4,
					$5, $6, $7, $8,
					$9, $10,
					$11, $12
				)
			`,
				projectRoot, f.RelPath,
				c.Kind, symbol,
				c.StartLine, c.EndLine, c.StartByte, c.EndByte,
				c.Content, contentHash,
				pgvector.NewVector(embeddings[j]), i.embedder.ModelName(),
			); err != nil {
				return fmt.Errorf("insert chunk %d: %w", j, err)
			}
		}
		return nil
	})
}

// pruneMissing removes file rows (and their cascaded chunks) for files that
// existed on a previous index run but were absent from this walk.
func (i *Indexer) pruneMissing(ctx context.Context, projectRoot string, seen map[string]bool) (int, error) {
	rows, err := i.pool.Query(ctx, `SELECT path FROM files WHERE project_root = $1`, projectRoot)
	if err != nil {
		return 0, err
	}
	var stale []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return 0, err
		}
		if !seen[p] {
			stale = append(stale, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(stale) == 0 {
		return 0, nil
	}
	tag, err := i.pool.Exec(ctx,
		`DELETE FROM files WHERE project_root = $1 AND path = ANY($2)`,
		projectRoot, stale,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// formatForEmbedding prepends a small metadata header to each chunk so the
// embedder sees the file path and symbol alongside the code body. This is a
// known retrieval-quality trick for code embeddings.
func formatForEmbedding(relPath string, c chunker.Chunk) string {
	header := "file: " + relPath + "\nkind: " + c.Kind
	if c.Symbol != "" {
		header += "\nsymbol: " + c.Symbol
	}
	return header + "\n\n" + c.Content
}

func resolveRoot(p string) (string, error) {
	if p == "" {
		return "", errors.New("indexer: project_root is required")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("indexer: resolve %s: %w", p, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("indexer: stat %s: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("indexer: project_root is not a directory: %s", abs)
	}
	return abs, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
