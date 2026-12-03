package main

import (
	"context"
	_ "embed"
	"log"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schemaSQL string

// store keeps the newest record of each producer and kind of a host in
// PostgreSQL; see schema.sql.
type store struct {
	pool *pgxpool.Pool
}

func openStore(ctx context.Context, config *pgxpool.Config) (*store, error) {
	// No JIT, for these connections alone: PostgreSQL compiles a query it
	// takes for costly, as the search's, and compiling takes a second
	// where running takes a tenth.
	config.ConnConfig.RuntimeParams["jit"] = "off"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	// The schema on every start, not a migration tool: there is one version
	// of it, and it only creates what is missing.
	if _, err := pool.Exec(ctx, schemaSQL); err != nil {
		pool.Close()
		return nil, err
	}
	s := &store{pool: pool}
	n, err := s.indexUncovered(ctx)
	if err != nil {
		pool.Close()
		return nil, err
	}
	if n > 0 {
		log.Printf("indexed %d records for search", n)
	}
	return s, nil
}

func (s *store) close() {
	s.pool.Close()
}
