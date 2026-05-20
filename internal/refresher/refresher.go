// Package refresher keeps every indexed codebase fresh. It runs in-process
// alongside the MCP server: on a fixed interval it reads every project_root
// recorded in the projects table and re-runs the incremental indexer over
// each one, so edits made on disk between manual index_codebase calls are
// picked up automatically.
package refresher

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/vanstinator/semantic-search/internal/indexer"
)

// Refresher periodically reindexes every project known to the database.
type Refresher struct {
	pool     *pgxpool.Pool
	indexer  *indexer.Indexer
	interval time.Duration
}

// New builds a Refresher that reindexes every project once per interval.
func New(pool *pgxpool.Pool, idx *indexer.Indexer, interval time.Duration) *Refresher {
	return &Refresher{pool: pool, indexer: idx, interval: interval}
}

// Run reindexes every known project once immediately, then again on every
// interval tick, until ctx is cancelled. It is meant to be launched as
// `go r.Run(ctx)`.
//
// Each cycle runs synchronously in this goroutine, so cycles can never
// overlap: a cycle that outruns the interval simply delays the next tick
// rather than stacking concurrent reindexes.
func (r *Refresher) Run(ctx context.Context) {
	r.refreshAll(ctx)

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.refreshAll(ctx)
		}
	}
}

// refreshAll reindexes every project recorded in the database. A failure on
// one project is logged and does not stop the rest; the indexer is itself
// incremental, so an unchanged project costs only sha256 comparisons.
func (r *Refresher) refreshAll(ctx context.Context) {
	roots, err := r.projectRoots(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return // shutting down
		}
		log.Printf("refresher: list projects failed: %v", err)
		return
	}
	if len(roots) == 0 {
		log.Print("refresher: cycle skipped — no projects indexed yet")
		return
	}

	log.Printf("refresher: cycle start — %d project(s)", len(roots))
	cycleStart := time.Now()
	var indexed, failed int

	for _, root := range roots {
		if ctx.Err() != nil {
			log.Printf("refresher: cycle interrupted by shutdown after %d/%d project(s)", indexed+failed, len(roots))
			return
		}

		log.Printf("refresher: indexing %s", root)
		start := time.Now()
		res, err := r.indexer.Index(ctx, root)
		took := time.Since(start).Round(time.Millisecond)
		if err != nil {
			failed++
			log.Printf("refresher: indexing %s failed after %s: %v", root, took, err)
			continue
		}
		indexed++
		log.Printf("refresher: indexed %s in %s — scanned=%d changed=%d skipped=%d deleted=%d chunks=%d",
			root, took,
			res.FilesScanned, res.FilesChanged, res.FilesSkipped, res.FilesDeleted, res.ChunksWritten)
	}

	log.Printf("refresher: cycle complete — %d indexed, %d failed in %s",
		indexed, failed, time.Since(cycleStart).Round(time.Millisecond))
}

// projectRoots returns every project_root in the database, oldest-indexed
// first. Ordering this way means that if a cycle is cut short by shutdown,
// the stalest projects were the ones that did get refreshed.
func (r *Refresher) projectRoots(ctx context.Context) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT root FROM projects ORDER BY indexed_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var roots []string
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return nil, err
		}
		roots = append(roots, root)
	}
	return roots, rows.Err()
}
