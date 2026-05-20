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
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
	ProjectRoot string `json:"project_root" jsonschema:"absolute filesystem path to the project's root directory; this path is the primary key under which the index is stored — pass the same value to search"`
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
	ProjectRoot string `json:"project_root" jsonschema:"absolute filesystem path to the project's root directory; must match the value previously passed to index_codebase"`
	Query       string `json:"query" jsonschema:"the natural-language query to search for"`
	TopK        int    `json:"top_k,omitempty" jsonschema:"maximum number of results to return (default 10)"`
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

// structuredOnly returns a CallToolResult whose Content slice is non-nil but
// empty. The SDK only auto-fills Content with a JSON dump of the structured
// result when Content == nil; setting it explicitly suppresses that duplicate
// while leaving StructuredContent for modern clients to read.
func structuredOnly() *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{}}
}

func (s *server) handleIndex(ctx context.Context, _ *mcp.CallToolRequest, args indexArgs) (*mcp.CallToolResult, indexResult, error) {
	r, err := s.indexer.Index(ctx, args.ProjectRoot)
	if err != nil {
		return nil, indexResult{}, err
	}
	return structuredOnly(), indexResult{
		ProjectRoot:   r.ProjectRoot,
		FilesScanned:  r.FilesScanned,
		FilesChanged:  r.FilesChanged,
		FilesSkipped:  r.FilesSkipped,
		FilesDeleted:  r.FilesDeleted,
		ChunksWritten: r.ChunksWritten,
	}, nil
}

func (s *server) handleSearch(ctx context.Context, _ *mcp.CallToolRequest, args searchArgs) (*mcp.CallToolResult, searchResult, error) {
	if args.Query == "" {
		return nil, searchResult{}, fmt.Errorf("query is required")
	}
	hits, err := s.indexer.Search(ctx, args.ProjectRoot, args.Query, args.TopK)
	if err != nil {
		return nil, searchResult{}, err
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
	return structuredOnly(), out, nil
}

func (s *server) newMCPServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "semantic-search",
		Version: "0.0.1",
	}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name: "index_codebase",
		Description: "Index a codebase for semantic search. " +
			"Pass the absolute path to the project's root directory as `project_root`. " +
			"Files are enumerated via `git ls-files` (so .gitignore is respected), " +
			"chunked along AST boundaries for known code languages or line windows for text, " +
			"embedded with voyage-code-3, and stored in Postgres. Subsequent calls re-index " +
			"only files whose sha256 has changed; files removed from disk are dropped from the index. " +
			"The `project_root` you pass here is the key used for retrieval — pass the same value to `search`.",
	}, s.handleIndex)

	mcp.AddTool(srv, &mcp.Tool{
		Name: "code_search",
		Description: "Semantic search over a previously indexed codebase. " +
			"Always pass `project_root` (the absolute path you used with `index_codebase`) " +
			"so the search is scoped to the right project. Uses two-stage retrieval: a vector " +
			"search over voyage-code-3 embeddings pulls a wide candidate pool, then rerank-2.5 " +
			"re-orders that pool against the query and returns the top-k. The `score` on each hit " +
			"is the reranker's relevance score (higher is better) when rerank is enabled, or " +
			"cosine similarity otherwise. Use natural-language descriptions of intent rather than " +
			"literal identifiers for best results.",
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

	migrations, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		log.Fatalf("migrations sub-fs: %v", err)
	}
	if err := db.Migrate(ctx, databaseURL, migrations); err != nil {
		log.Fatalf("migrate: %v", err)
	}

	pool, err := db.Connect(ctx, databaseURL)
	if err != nil {
		log.Fatalf("db connect: %v", err)
	}
	defer pool.Close()

	embedder, err := voyage.New(voyageKey)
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

	srv := &server{indexer: indexer.New(pool, embedder, reranker)}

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
