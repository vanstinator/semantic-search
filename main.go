package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vanstinator/semantic-search/internal/api"
	"github.com/vanstinator/semantic-search/internal/db"
	"github.com/vanstinator/semantic-search/internal/embedder/voyage"
	"github.com/vanstinator/semantic-search/internal/indexer"
	"github.com/vanstinator/semantic-search/internal/refresher"
)

// defaultReindexInterval is how often the background refresher reindexes
// every known project. Override with REINDEX_INTERVAL (a Go duration, e.g.
// "10m" or "30s"); set it to "off" to disable the refresher entirely.
const defaultReindexInterval = 5 * time.Minute

//go:embed migrations/*.sql
var migrationsFS embed.FS

// --- MCP tool: index_codebase ---

type indexArgs struct {
	ProjectRoot string `json:"project_root" jsonschema:"Absolute filesystem path to the root directory of the codebase to index. Use the same value when you later call code_search to search this codebase."`
}

type indexResult struct {
	ProjectRoot   string `json:"project_root"`
	FilesScanned  int    `json:"files_scanned"`
	FilesChanged  int    `json:"files_changed"`
	FilesSkipped  int    `json:"files_skipped"`
	FilesDeleted  int    `json:"files_deleted"`
	ChunksWritten int    `json:"chunks_written"`
}

// --- MCP tool: search ---

type searchArgs struct {
	ProjectRoot string `json:"project_root" jsonschema:"Absolute filesystem path to the codebase to search. Must be the same path you previously passed to index_codebase."`
	Query       string `json:"query" jsonschema:"REQUIRED natural-language description of what the code does, phrased as a sentence or phrase about behavior or intent, e.g. 'where retry logic is applied to HTTP requests'. This is a semantic search, not grep: never pass bare identifiers, symbol names, file names, or keyword fragments — always describe the code the way you would explain it to another engineer."`
	TopK        int    `json:"top_k,omitempty" jsonschema:"Maximum number of results to return. Optional; defaults to 10. Increase it for broad exploration, lower it when you want only the closest match."`
}

type searchHit struct {
	FilePath  string  `json:"file_path"`
	Language  string  `json:"language"`
	Kind      string  `json:"kind"`
	Symbol    string  `json:"symbol,omitempty"`
	StartLine int     `json:"start_line"`
	EndLine   int     `json:"end_line"`
	Score     float64 `json:"score"`
	Content   string  `json:"content"`
}

type searchResult struct {
	ProjectRoot string      `json:"project_root"`
	Hits        []searchHit `json:"hits"`
}

type server struct {
	indexer *indexer.Indexer
}

// textResult wraps s as the sole Content of a tool result. The handlers pair
// it with a nil `any` structured value so the SDK emits no structuredContent
// and no output schema: Claude Code drops the Content blocks entirely whenever
// structuredContent is present, so a text-only result is the only way the
// model reliably receives this text rather than a raw JSON dump.
func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func formatIndexResult(r indexResult) string {
	return fmt.Sprintf("Indexed %s\n"+
		"  files scanned: %d\n"+
		"  files changed: %d\n"+
		"  files skipped: %d\n"+
		"  files deleted: %d\n"+
		"  chunks written: %d",
		r.ProjectRoot, r.FilesScanned, r.FilesChanged,
		r.FilesSkipped, r.FilesDeleted, r.ChunksWritten)
}

func formatSearchResult(r searchResult) string {
	if len(r.Hits) == 0 {
		return fmt.Sprintf("No results in %s.", r.ProjectRoot)
	}
	noun := "results"
	if len(r.Hits) == 1 {
		noun = "result"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s in %s\n", len(r.Hits), noun, r.ProjectRoot)
	for i, h := range r.Hits {
		desc := h.Kind
		if h.Symbol != "" {
			desc = strings.TrimSpace(h.Kind + " " + h.Symbol)
		}
		if desc != "" {
			desc = "  " + desc
		}
		fmt.Fprintf(&b, "\n%d. %s:%d-%d%s  score %.3f\n",
			i+1, h.FilePath, h.StartLine, h.EndLine, desc, h.Score)
		b.WriteString(h.Content)
		if !strings.HasSuffix(h.Content, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func (s *server) handleIndex(ctx context.Context, _ *mcp.CallToolRequest, args indexArgs) (*mcp.CallToolResult, any, error) {
	r, err := s.indexer.Index(ctx, args.ProjectRoot)
	if err != nil {
		return nil, nil, err
	}
	out := indexResult{
		ProjectRoot:   r.ProjectRoot,
		FilesScanned:  r.FilesScanned,
		FilesChanged:  r.FilesChanged,
		FilesSkipped:  r.FilesSkipped,
		FilesDeleted:  r.FilesDeleted,
		ChunksWritten: r.ChunksWritten,
	}
	return textResult(formatIndexResult(out)), nil, nil
}

func (s *server) handleSearch(ctx context.Context, _ *mcp.CallToolRequest, args searchArgs) (*mcp.CallToolResult, any, error) {
	if args.Query == "" {
		return nil, nil, fmt.Errorf("query is required")
	}
	hits, err := s.indexer.Search(ctx, args.ProjectRoot, args.Query, args.TopK)
	if err != nil {
		return nil, nil, err
	}
	out := searchResult{ProjectRoot: args.ProjectRoot, Hits: make([]searchHit, 0, len(hits))}
	for _, h := range hits {
		out.Hits = append(out.Hits, searchHit{
			FilePath:  h.FilePath,
			Language:  h.Language,
			Kind:      h.Kind,
			Symbol:    h.Symbol,
			StartLine: h.StartLine,
			EndLine:   h.EndLine,
			Score:     h.Score,
			Content:   h.Content,
		})
	}
	return textResult(formatSearchResult(out)), nil, nil
}

func (s *server) newMCPServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "semantic-search",
		Version: "0.0.1",
	}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name: "index_codebase",
		Description: "Build or refresh the semantic search index for a codebase. " +
			"Call this before using `code_search` on a project, and call it again whenever " +
			"files have changed and you want fresh results. Pass the absolute path to the " +
			"project's root directory as `project_root`. Indexing is incremental and safe to " +
			"re-run: only changed files are re-processed, so repeat calls are cheap. " +
			"Remember the exact `project_root` you pass — you must give the same value to " +
			"`code_search` to search this codebase.",
	}, s.handleIndex)

	mcp.AddTool(srv, &mcp.Tool{
		Name: "code_search",
		Description: "Search a codebase by meaning to find the code relevant to a task. " +
			"Use this to locate where functionality lives when you don't know the exact file " +
			"or symbol name — for example before making a change, answering a question about " +
			"the code, or exploring an unfamiliar project. The codebase must be indexed first " +
			"with `index_codebase`; pass the same `project_root` you used there. " +
			"CRITICAL: the `query` MUST be a full natural-language description of what the " +
			"code does — a phrase or sentence describing behavior, intent, or a task " +
			"(e.g. \"where user sessions are validated\" or \"retry logic for failed HTTP " +
			"requests\"). DO NOT pass bare identifiers, symbol names, file names, or " +
			"keyword fragments — this is a semantic search, not grep, and identifier-style " +
			"queries produce poor results. Always phrase the query the way you would " +
			"describe the code to another engineer. Each result " +
			"includes its file path and line range; a higher `score` means a stronger match. " +
			"If results look incomplete or stale, re-run `index_codebase` and search again.",
	}, s.handleSearch)

	return srv
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}
	voyageKey := os.Getenv("VOYAGE_API_KEY")
	if voyageKey == "" {
		log.Fatal("VOYAGE_API_KEY is required")
	}

	// INDEX_CONCURRENCY sets how many files a sync indexes in parallel.
	concurrency := indexer.DefaultConcurrency
	if v := os.Getenv("INDEX_CONCURRENCY"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1024 {
			log.Fatalf("invalid INDEX_CONCURRENCY %q: want a positive integer (max 1024)", v)
		}
		concurrency = n
	}

	// VOYAGE_MAX_RPM caps how high the adaptive embedding limiter may probe;
	// unset leaves the client's default ceiling in place.
	var voyageOpts []voyage.Option
	if v := os.Getenv("VOYAGE_MAX_RPM"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			log.Fatalf("invalid VOYAGE_MAX_RPM %q: want a positive integer", v)
		}
		voyageOpts = append(voyageOpts, voyage.WithMaxRPM(n))
		log.Printf("voyage embedding ceiling: %d RPM", n)
	}

	migrations, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		log.Fatalf("migrations sub-fs: %v", err)
	}
	if err := db.Migrate(ctx, databaseURL, migrations); err != nil {
		log.Fatalf("migrate: %v", err)
	}

	// One connection per indexing worker, plus headroom for status and
	// search queries that run while a sync is in flight.
	pool, err := db.Connect(ctx, databaseURL, int32(concurrency)+8)
	if err != nil {
		log.Fatalf("db connect: %v", err)
	}
	defer pool.Close()

	embedder, err := voyage.New(voyageKey, voyageOpts...)
	if err != nil {
		log.Fatalf("voyage client: %v", err)
	}

	// Two-stage retrieval is on by default with rerank-2.5. Set
	// VOYAGE_RERANK_MODEL to a different model name (e.g. rerank-2.5-lite)
	// to swap, or to "off" to disable the second stage entirely.
	var reranker indexer.Reranker
	rerankModel := os.Getenv("VOYAGE_RERANK_MODEL")
	if rerankModel == "" {
		rerankModel = "rerank-2.5"
	}
	if rerankModel != "off" {
		r, err := voyage.NewReranker(voyageKey, voyage.WithRerankModel(rerankModel))
		if err != nil {
			log.Fatalf("voyage reranker: %v", err)
		}
		reranker = r
		log.Printf("rerank enabled: model=%s", rerankModel)
	} else {
		log.Print("rerank disabled (VOYAGE_RERANK_MODEL=off)")
	}

	srv := &server{indexer: indexer.New(pool, embedder, reranker, indexer.WithConcurrency(concurrency))}
	log.Printf("indexing concurrency: %d workers", concurrency)

	// Background refresher: reindex every known project on an interval so
	// on-disk edits are picked up without a manual index_codebase call.
	reindexInterval := defaultReindexInterval
	switch v := os.Getenv("REINDEX_INTERVAL"); v {
	case "":
		// keep the default
	case "off":
		reindexInterval = 0
	default:
		d, err := time.ParseDuration(v)
		if err != nil {
			log.Fatalf("invalid REINDEX_INTERVAL %q: %v", v, err)
		}
		reindexInterval = d
	}
	if reindexInterval > 0 {
		go refresher.New(pool, srv.indexer, reindexInterval).Run(ctx)
		log.Printf("background reindex every %s", reindexInterval)
	} else {
		log.Print("background reindex disabled (REINDEX_INTERVAL=off)")
	}

	mcpServer := srv.newMCPServer()
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return mcpServer
	}, nil)

	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpHandler)
	mux.Handle("/api/", api.New(srv.indexer, pool))

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("listening on %s", addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
}
