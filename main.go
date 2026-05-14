package main

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/vanstinator/semantic-search/internal/db"
	"github.com/vanstinator/semantic-search/internal/embedder/voyage"
	"github.com/vanstinator/semantic-search/internal/indexer"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type searchArgs struct {
	Query string `json:"query" jsonschema:"the natural-language query to search for"`
	TopK  int    `json:"top_k,omitempty" jsonschema:"maximum number of results to return (default 10)"`
}

type searchHit struct {
	ID    string  `json:"id"`
	Score float64 `json:"score"`
	Text  string  `json:"text"`
}

type searchResult struct {
	Hits []searchHit `json:"hits"`
}

type server struct {
	pool     *pgxpool.Pool
	embedder indexer.Embedder
}

func (s *server) handleSearch(_ context.Context, _ *mcp.CallToolRequest, args searchArgs) (*mcp.CallToolResult, searchResult, error) {
	out := searchResult{
		Hits: []searchHit{
			{ID: "stub-1", Score: 0.0, Text: "stub result for query: " + args.Query},
		},
	}
	return nil, out, nil
}

func (s *server) newMCPServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "semantic-search",
		Version: "0.0.1",
	}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "search",
		Description: "Semantic search over the indexed corpus. Returns the top-k most relevant chunks for the query.",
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

	pool, err := db.Connect(ctx, databaseURL)
	if err != nil {
		log.Fatalf("db connect: %v", err)
	}
	defer pool.Close()

	migrations, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		log.Fatalf("migrations sub-fs: %v", err)
	}
	if err := db.Migrate(ctx, pool, migrations); err != nil {
		log.Fatalf("migrate: %v", err)
	}

	embedder, err := voyage.New(voyageKey)
	if err != nil {
		log.Fatalf("voyage client: %v", err)
	}

	srv := &server{pool: pool, embedder: embedder}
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
