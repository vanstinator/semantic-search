package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvectorpgx "github.com/pgvector/pgvector-go/pgx"
)

// Connect opens a pgxpool against databaseURL and registers the pgvector type
// codec on every new connection. The pgvector extension must already be
// installed in the database (i.e. migrations must have run) before calling
// this — RegisterTypes queries the type's OID and will fail otherwise.
//
// minConns raises the pool's maximum connection count when it would
// otherwise be lower. Concurrent indexing holds one transaction per worker,
// so the pool needs a connection for every worker plus headroom for status
// queries; an explicit pool_max_conns in databaseURL is honored when larger.
func Connect(ctx context.Context, databaseURL string, minConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("db: parse url: %w", err)
	}
	if cfg.MaxConns < minConns {
		cfg.MaxConns = minConns
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		return pgvectorpgx.RegisterTypes(ctx, conn)
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	return pool, nil
}
