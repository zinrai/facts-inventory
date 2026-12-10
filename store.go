package main

import (
	"context"
	_ "embed"
	"strings"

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
	s := &store{pool: pool}
	// Nothing is made from the records here: what is derived from a record
	// is derived after it arrives, by makeSearchable, so a start takes as
	// long with a hundred thousand hosts as with none.
	if err := s.applySchema(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// applySchema applies the schema on every start, not through a migration
// tool: there is one version of it, and it only creates what is missing.
// One statement at a time, not the file at once: sent together they are
// one transaction, which keeps the lock on every table whose index it
// looked for while it waits for the next, and deadlocks with the requests
// of a facts-inventory that is running.
func (s *store) applySchema(ctx context.Context) error {
	for _, statement := range strings.SplitAfter(schemaSQL, ";\n") {
		if _, err := s.pool.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) close() {
	s.pool.Close()
}
