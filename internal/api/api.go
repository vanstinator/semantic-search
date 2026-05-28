// Package api exposes a small JSON/HTTP surface for the VSCode extension.
// It lives alongside the MCP endpoint and reuses the same Indexer and
// database pool: /api/status reports per-project counts, /api/sync runs an
// incremental index while streaming per-file progress as Server-Sent Events,
// and /api/search runs a semantic search.
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/vanstinator/semantic-search/internal/indexer"
)

// Handler serves the /api/* routes.
type Handler struct {
	mux   *http.ServeMux
	idx   *indexer.Indexer
	pool  *pgxpool.Pool
	coord *coordinator
}

// New builds the /api/* handler. Mount it at "/api/".
func New(idx *indexer.Indexer, pool *pgxpool.Pool) *Handler {
	h := &Handler{idx: idx, pool: pool, coord: newCoordinator()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", h.status)
	mux.HandleFunc("POST /api/sync", h.sync)
	mux.HandleFunc("POST /api/search", h.search)
	h.mux = mux
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// coordinator enforces one in-flight sync per project root and keeps the
// latest progress snapshot so /api/status can report a sync triggered by a
// different request (e.g. the panel was reopened mid-sync).
type coordinator struct {
	mu     sync.Mutex
	active map[string]*indexer.Progress
}

func newCoordinator() *coordinator {
	return &coordinator{active: make(map[string]*indexer.Progress)}
}

// begin claims root for syncing. ok is false if a sync is already running.
func (c *coordinator) begin(root string) (ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, busy := c.active[root]; busy {
		return false
	}
	c.active[root] = &indexer.Progress{}
	return true
}

func (c *coordinator) update(root string, p indexer.Progress) {
	c.mu.Lock()
	if _, ok := c.active[root]; ok {
		c.active[root] = &p
	}
	c.mu.Unlock()
}

func (c *coordinator) end(root string) {
	c.mu.Lock()
	delete(c.active, root)
	c.mu.Unlock()
}

func (c *coordinator) snapshot(root string) (indexer.Progress, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.active[root]
	if !ok {
		return indexer.Progress{}, false
	}
	return *p, true
}

type statusResponse struct {
	ProjectRoot string            `json:"project_root"`
	Indexed     bool              `json:"indexed"`
	FileCount   int               `json:"file_count"`
	ChunkCount  int               `json:"chunk_count"`
	LastIndexed string            `json:"last_indexed,omitempty"`
	Syncing     bool              `json:"syncing"`
	Progress    *indexer.Progress `json:"progress,omitempty"`
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	rawRoot := r.URL.Query().Get("project_root")
	if rawRoot == "" {
		writeError(w, http.StatusBadRequest, "project_root is required")
		return
	}
	root, err := indexer.CanonicalizeRoot(rawRoot)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	resp := statusResponse{ProjectRoot: root}

	var lastIndexed pgxText
	err = h.pool.QueryRow(r.Context(),
		`SELECT to_char(indexed_at, 'YYYY-MM-DD"T"HH24:MI:SSOF') FROM projects WHERE root = $1`,
		root,
	).Scan(&lastIndexed)
	switch {
	case err == nil:
		resp.Indexed = true
		resp.LastIndexed = lastIndexed.string
	case err == pgx.ErrNoRows:
		// project not indexed yet — leave defaults
	default:
		writeError(w, http.StatusInternalServerError, "status: "+err.Error())
		return
	}

	if resp.Indexed {
		if err := h.pool.QueryRow(r.Context(),
			`SELECT count(*) FROM files WHERE project_root = $1`, root,
		).Scan(&resp.FileCount); err != nil {
			writeError(w, http.StatusInternalServerError, "status: "+err.Error())
			return
		}
		if err := h.pool.QueryRow(r.Context(),
			`SELECT count(*) FROM chunks WHERE project_root = $1`, root,
		).Scan(&resp.ChunkCount); err != nil {
			writeError(w, http.StatusInternalServerError, "status: "+err.Error())
			return
		}
	}

	if p, ok := h.coord.snapshot(root); ok {
		resp.Syncing = true
		resp.Progress = &p
	}

	writeJSON(w, http.StatusOK, resp)
}

// sync runs an incremental index of project_root and streams progress as
// Server-Sent Events: a series of `progress` events, then one terminal
// `result` or `error` event. The HTTP request stays open for the full run.
func (h *Handler) sync(w http.ResponseWriter, r *http.Request) {
	rawRoot := r.URL.Query().Get("project_root")
	if rawRoot == "" {
		writeError(w, http.StatusBadRequest, "project_root is required")
		return
	}
	// Canonicalize up front so the coordinator's in-flight slot is keyed by
	// the same path the indexer will register: two callers requesting a sync
	// for the same repo via different paths (subdir, worktree, /tmp checkout)
	// must contend for one slot, not race past each other into a double walk.
	root, err := indexer.CanonicalizeRoot(rawRoot)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	if !h.coord.begin(root) {
		writeError(w, http.StatusConflict, "a sync is already running for this project")
		return
	}
	defer h.coord.end(root)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	send := func(event string, payload any) {
		b, _ := json.Marshal(payload)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		flusher.Flush()
	}

	res, err := h.idx.IndexWithProgress(r.Context(), root, func(p indexer.Progress) {
		h.coord.update(root, p)
		send("progress", p)
	})
	if err != nil {
		send("error", map[string]string{"message": err.Error()})
		return
	}
	send("result", map[string]any{
		"project_root":   res.ProjectRoot,
		"files_scanned":  res.FilesScanned,
		"files_changed":  res.FilesChanged,
		"files_skipped":  res.FilesSkipped,
		"files_deleted":  res.FilesDeleted,
		"chunks_written": res.ChunksWritten,
	})
}

type searchRequest struct {
	ProjectRoot string `json:"project_root"`
	Query       string `json:"query"`
	TopK        int    `json:"top_k"`
}

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	var req searchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.ProjectRoot == "" || req.Query == "" {
		writeError(w, http.StatusBadRequest, "project_root and query are required")
		return
	}

	hits, err := h.idx.Search(r.Context(), req.ProjectRoot, req.Query, req.TopK)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "search: "+err.Error())
		return
	}

	out := make([]map[string]any, 0, len(hits))
	for _, hit := range hits {
		out = append(out, map[string]any{
			"file_path":  hit.FilePath,
			"language":   hit.Language,
			"kind":       hit.Kind,
			"symbol":     hit.Symbol,
			"start_line": hit.StartLine,
			"end_line":   hit.EndLine,
			"score":      hit.Score,
			"content":    hit.Content,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": out})
}

// pgxText scans a possibly-NULL text column into a plain string.
type pgxText struct{ string }

func (t *pgxText) Scan(v any) error {
	if v == nil {
		t.string = ""
		return nil
	}
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("pgxText: expected string, got %T", v)
	}
	t.string = s
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
