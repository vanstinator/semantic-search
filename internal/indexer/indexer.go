package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"
	"golang.org/x/sync/errgroup"

	"github.com/vanstinator/semantic-search/internal/chunker"
	"github.com/vanstinator/semantic-search/internal/walker"
)

// Indexer ties together file enumeration, chunking, embedding, and persistence
// for a single Postgres pool. Index and Search are both keyed by project_root
// so a single database can hold many independently-indexed codebases.
type Indexer struct {
	pool     *pgxpool.Pool
	embedder Embedder
	// reranker is optional; nil means Search returns vector-index results
	// directly. When set, Search retrieves a wider candidate pool and lets
	// the reranker pick the final top-k.
	reranker Reranker
	// concurrency bounds how many files IndexWithProgress processes in
	// parallel. The embedder's own rate limiter caps the outbound API
	// request rate; this caps goroutines, in-flight file content, and the
	// database connections held by writes.
	concurrency int
}

// DefaultConcurrency is the worker count used when WithConcurrency is not
// given. File indexing is I/O-bound — each worker spends most of its time
// waiting on an embedding request — so the pool is sized above GOMAXPROCS.
const DefaultConcurrency = 16

// Option configures an Indexer.
type Option func(*Indexer)

// WithConcurrency sets how many files are indexed in parallel. Values below 1
// are ignored. The database pool must have a connection per worker plus
// headroom; see db.Connect.
func WithConcurrency(n int) Option {
	return func(i *Indexer) {
		if n > 0 {
			i.concurrency = n
		}
	}
}

func New(pool *pgxpool.Pool, embedder Embedder, reranker Reranker, opts ...Option) *Indexer {
	i := &Indexer{
		pool:        pool,
		embedder:    embedder,
		reranker:    reranker,
		concurrency: DefaultConcurrency,
	}
	for _, opt := range opts {
		opt(i)
	}
	return i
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

// Two-stage retrieval: pull a wider candidate pool from the vector index,
// then let the reranker pick the requested top-k. The pool is 5× topK
// clamped to [50, 200]; Voyage's reranker accepts up to 1,000 docs per
// request and the 600K token budget is plenty of headroom for code chunks
// at this scale.
const (
	rerankPoolMultiplier = 5
	rerankPoolMin        = 50
	rerankPoolMax        = 200
)

// Progress is an incremental status update emitted during an Index run so
// callers (the REST API's sync endpoint) can drive a progress bar.
type Progress struct {
	Phase          string `json:"phase"` // "index", "prune", "done"
	FilesTotal     int    `json:"files_total"`
	FilesProcessed int    `json:"files_processed"`
	// CurrentFile is a recently-completed file. With concurrent indexing
	// there is no single in-flight file; this is whichever worker finished
	// most recently when the update was emitted.
	CurrentFile string `json:"current_file,omitempty"`
}

// ProgressFunc receives Progress updates. During the indexing phase it is
// invoked from one dedicated goroutine — never concurrently — so it need not
// be safe for concurrent use. It must still return promptly: a slow callback
// delays progress updates, though it no longer holds up indexing itself.
type ProgressFunc func(Progress)

// Index walks projectRoot, chunks each text file, embeds new/changed chunks,
// and writes them. It is IndexWithProgress with no progress reporting.
func (i *Indexer) Index(ctx context.Context, projectRoot string) (*IndexResult, error) {
	return i.IndexWithProgress(ctx, projectRoot, nil)
}

// IndexWithProgress is Index with per-file progress reporting. Files unchanged
// since last index (matching sha256) are skipped. Files present in the
// database but no longer on disk are removed. progress may be nil.
//
// Files are indexed by a pool of i.concurrency workers. The pool bounds
// goroutines and database connections; the embedder's own rate limiter — not
// this pool — governs the outbound API request rate. The first worker error
// cancels the rest and is returned, along with a result holding whatever
// completed before the failure.
func (i *Indexer) IndexWithProgress(ctx context.Context, projectRoot string, progress ProgressFunc) (*IndexResult, error) {
	emit := func(p Progress) {
		if progress != nil {
			progress(p)
		}
	}

	absRoot, err := CanonicalizeRoot(projectRoot)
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

	// The set of on-disk files, built up front: pruneMissing needs it, and
	// building it here keeps the worker goroutines off a shared map.
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		seen[f.RelPath] = true
	}

	emit(Progress{Phase: "index", FilesTotal: len(files)})

	// Run totals, written by every worker and read by the progress emitter
	// and the final result. Atomics keep both sides race-free.
	var filesChanged, filesSkipped, chunksWritten atomic.Int64

	// Progress emitter. One goroutine owns every progress() call, so the
	// callback never sees concurrent invocations and no lock is held across
	// its I/O. Workers bump the atomics above plus a last-file pointer, then
	// send a coalescing ping; the emitter reads current values on each ping.
	// A full ping buffer is simply skipped — progress is advisory, and the
	// atomics, not the ping count, carry the authoritative totals.
	var lastFile atomic.Pointer[string]
	ping := make(chan struct{}, 1)
	emitterDone := make(chan struct{})
	go func() {
		defer close(emitterDone)
		for range ping {
			current := ""
			if p := lastFile.Load(); p != nil {
				current = *p
			}
			emit(Progress{
				Phase:          "index",
				FilesTotal:     len(files),
				FilesProcessed: int(filesChanged.Load() + filesSkipped.Load()),
				CurrentFile:    current,
			})
		}
	}()

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(i.concurrency)
	for _, f := range files {
		if gctx.Err() != nil {
			break // a worker already failed; stop enqueuing
		}
		g.Go(func() error {
			changed, chunkCount, err := i.indexFile(gctx, absRoot, f)
			if err != nil {
				return err
			}
			if changed {
				filesChanged.Add(1)
				chunksWritten.Add(int64(chunkCount))
			} else {
				filesSkipped.Add(1)
			}
			rel := f.RelPath
			lastFile.Store(&rel)
			select {
			case ping <- struct{}{}:
			default:
			}
			return nil
		})
	}
	indexErr := g.Wait()

	// g.Wait has joined every worker, so no further ping sends can occur:
	// closing is safe and drains the emitter to a stop.
	close(ping)
	<-emitterDone

	result.FilesChanged = int(filesChanged.Load())
	result.FilesSkipped = int(filesSkipped.Load())
	result.ChunksWritten = int(chunksWritten.Load())
	if indexErr != nil {
		return result, indexErr
	}

	emit(Progress{Phase: "prune", FilesTotal: len(files), FilesProcessed: len(files)})
	deleted, err := i.pruneMissing(ctx, absRoot, seen)
	if err != nil {
		return result, fmt.Errorf("indexer: prune: %w", err)
	}
	result.FilesDeleted = deleted

	emit(Progress{Phase: "done", FilesTotal: len(files), FilesProcessed: len(files)})
	return result, nil
}

// indexFile indexes one file: read it, hash it, and — when the content has
// changed since the last run — chunk, embed, and persist it. changed is
// false when the file was unchanged and skipped. It is safe to call
// concurrently for distinct files; each file's rows are written in their own
// transaction and never overlap another file's.
func (i *Indexer) indexFile(ctx context.Context, projectRoot string, f walker.File) (changed bool, chunkCount int, err error) {
	content, err := os.ReadFile(f.AbsPath)
	if err != nil {
		return false, 0, fmt.Errorf("indexer: read %s: %w", f.RelPath, err)
	}
	hash := sha256Hex(content)
	chunkerVersion := chunker.LanguageVersion(f.Language)

	var (
		existingHash    string
		existingVersion int
	)
	err = i.pool.QueryRow(ctx,
		`SELECT sha256, chunker_version FROM files WHERE project_root = $1 AND path = $2`,
		projectRoot, f.RelPath,
	).Scan(&existingHash, &existingVersion)
	if err == nil && existingHash == hash && existingVersion == chunkerVersion {
		return false, 0, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, 0, fmt.Errorf("indexer: lookup %s: %w", f.RelPath, err)
	}

	preamble, chunks, err := chunker.Split(f.Language, content)
	if err != nil {
		return false, 0, fmt.Errorf("indexer: chunk %s: %w", f.RelPath, err)
	}

	embeddings, err := i.embedChunks(ctx, f.RelPath, preamble, chunks)
	if err != nil {
		return false, 0, err
	}

	if err := i.writeFile(ctx, projectRoot, f, hash, chunkerVersion, preamble, chunks, embeddings); err != nil {
		return false, 0, fmt.Errorf("indexer: write %s: %w", f.RelPath, err)
	}
	return true, len(chunks), nil
}

// Search embeds the query and returns the top-k chunks for the given
// project. When a reranker is configured, it's used as a second stage: the
// vector index supplies a wider candidate pool, the reranker picks the
// final top-k and replaces cosine similarity with its relevance score.
func (i *Indexer) Search(ctx context.Context, projectRoot, query string, topK int) ([]Hit, error) {
	if topK <= 0 {
		topK = 5
	}
	absRoot, err := CanonicalizeRoot(projectRoot)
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

	candidateK := topK
	if i.reranker != nil {
		candidateK = topK * rerankPoolMultiplier
		if candidateK < rerankPoolMin {
			candidateK = rerankPoolMin
		}
		if candidateK > rerankPoolMax {
			candidateK = rerankPoolMax
		}
	}

	rows, err := i.pool.Query(ctx, `
		SELECT
			c.file_path,
			f.language,
			c.kind,
			COALESCE(c.symbol, ''),
			c.start_line,
			c.end_line,
			c.content,
			f.context,
			1 - (c.embedding <=> $1) AS score
		FROM chunks c
		JOIN files f ON f.project_root = c.project_root AND f.path = c.file_path
		WHERE c.project_root = $2
		ORDER BY c.embedding <=> $1
		LIMIT $3
	`, qvec, absRoot, candidateK)
	if err != nil {
		return nil, fmt.Errorf("indexer: search query: %w", err)
	}
	defer rows.Close()

	var hits []Hit
	var contexts []string
	for rows.Next() {
		h := Hit{ProjectRoot: absRoot}
		var fileContext string
		if err := rows.Scan(&h.FilePath, &h.Language, &h.Kind, &h.Symbol, &h.StartLine, &h.EndLine, &h.Content, &fileContext, &h.Score); err != nil {
			return nil, fmt.Errorf("indexer: scan hit: %w", err)
		}
		hits = append(hits, h)
		contexts = append(contexts, fileContext)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if i.reranker == nil || len(hits) <= 1 {
		if len(hits) > topK {
			hits = hits[:topK]
		}
		return hits, nil
	}

	docs := make([]string, len(hits))
	for j, h := range hits {
		docs[j] = formatChunkForModel(h.FilePath, contexts[j], h.Kind, h.Symbol, h.Content)
	}
	indexes, scores, err := i.reranker.Rerank(ctx, query, docs, topK)
	if err != nil {
		return nil, fmt.Errorf("indexer: rerank: %w", err)
	}
	out := make([]Hit, len(indexes))
	for j, idx := range indexes {
		if idx < 0 || idx >= len(hits) {
			return nil, fmt.Errorf("indexer: reranker returned out-of-range index %d", idx)
		}
		h := hits[idx]
		h.Score = scores[j]
		out[j] = h
	}
	return out, nil
}

// embedChunks builds the embedding-input strings for each chunk (with the file
// path, preamble, and symbol prepended as context) and embeds them in batches.
func (i *Indexer) embedChunks(ctx context.Context, relPath, preamble string, chunks []chunker.Chunk) ([][]float32, error) {
	if len(chunks) == 0 {
		return nil, nil
	}
	inputs := make([]string, len(chunks))
	for j, c := range chunks {
		inputs[j] = formatChunkForModel(relPath, preamble, c.Kind, c.Symbol, c.Content)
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
func (i *Indexer) writeFile(ctx context.Context, projectRoot string, f walker.File, hash string, chunkerVersion int, fileContext string, chunks []chunker.Chunk, embeddings [][]float32) error {
	return pgx.BeginFunc(ctx, i.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO files (project_root, path, sha256, language, byte_size, context, chunker_version, indexed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now())
			ON CONFLICT (project_root, path) DO UPDATE
				SET sha256          = EXCLUDED.sha256,
				    language        = EXCLUDED.language,
				    byte_size       = EXCLUDED.byte_size,
				    context         = EXCLUDED.context,
				    chunker_version = EXCLUDED.chunker_version,
				    indexed_at      = now()
		`, projectRoot, f.RelPath, hash, f.Language, f.SizeBytes, fileContext, chunkerVersion); err != nil {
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

// formatChunkForModel prepends context to a chunk so the embedder (at index
// time) and the reranker (at search time) both see the file path, symbol, and
// file preamble (package/module clause + imports) alongside the code body.
// The preamble recovers signal a bare declaration loses — which package the
// chunk lives in and what it imports. It's stored on the files row so the
// search side can reproduce the exact shape the embedder saw, keeping the two
// stages calibrated to each other.
func formatChunkForModel(relPath, fileContext, kind, symbol, content string) string {
	header := "file: " + relPath + "\nkind: " + kind
	if symbol != "" {
		header += "\nsymbol: " + symbol
	}
	body := content
	if fileContext != "" {
		body = fileContext + "\n\n" + content
	}
	return header + "\n\n" + body
}

// CanonicalizeRoot resolves a caller-supplied project_root to a stable
// canonical path. Subdirectories, symlinked paths, linked git worktrees, and
// `/tmp/...` checkouts of the same repository all collapse onto a single
// value — the main worktree's absolute, symlink-resolved path — so a project
// is never indexed twice under different names by mis-aimed callers.
//
// For paths inside a git repository, the canonical root is the main worktree
// (the first entry of `git worktree list --porcelain`, which is shared across
// linked worktrees of the same repo). Submodules have their own worktree set,
// so they canonicalize to themselves rather than the parent project.
//
// For non-git directories, the canonical form is filepath.Abs +
// filepath.EvalSymlinks. Empty, non-existent, or non-directory inputs return
// an error.
func CanonicalizeRoot(p string) (string, error) {
	if p == "" {
		return "", errors.New("indexer: project_root is required")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("indexer: resolve %s: %w", p, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("indexer: resolve symlinks for %s: %w", abs, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("indexer: stat %s: %w", resolved, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("indexer: project_root is not a directory: %s", resolved)
	}

	// `git worktree list --porcelain` always lists the main worktree first.
	// Running it from inside a subdirectory, a linked worktree, or a submodule
	// all yield the right answer because git resolves the enclosing repo on
	// its own. A non-git directory makes the command fail; we fall back to
	// the resolved abs path then.
	out, err := exec.Command("git", "-C", resolved, "worktree", "list", "--porcelain").Output()
	if err != nil {
		return resolved, nil
	}
	for _, line := range strings.Split(string(out), "\n") {
		rest, ok := strings.CutPrefix(line, "worktree ")
		if !ok {
			continue
		}
		wt := strings.TrimSpace(rest)
		// Git emits absolute paths here, but evaluate symlinks for parity
		// with the non-git path so equivalent inputs hash to the same key.
		if r, err := filepath.EvalSymlinks(wt); err == nil {
			return r, nil
		}
		return wt, nil
	}
	return resolved, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
