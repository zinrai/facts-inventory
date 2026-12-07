package main

import (
	"context"
	_ "embed"
	"errors"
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
	if err := s.prepare(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// prepare makes the database ready for requests. Nothing is made from the
// records here: what is derived from a record is derived after it
// arrives, by makeSearchable, so a start takes as long with a hundred
// thousand hosts as with none.
func (s *store) prepare(ctx context.Context) error {
	if err := s.refuseTablesOfBefore(ctx); err != nil {
		return err
	}
	return s.applySchema(ctx)
}

// refuseTablesOfBefore stops on the tables of a facts-inventory that kept
// the records by machine_id, a host's own values with its links, the
// objects with what their records named per host, or the objects as
// jsonb. Each by a column it had and this one has not. No migration: the
// hosts send their records again, and a database made again holds in a
// day what this one held.
func (s *store) refuseTablesOfBefore(ctx context.Context) error {
	var before bool
	err := s.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = current_schema()
                 AND (table_name, column_name) IN (('latest', 'machine_id'), ('host_objects', 'own'), ('objects', 'per_host'), ('objects', 'obj')))`).Scan(&before)
	if err != nil {
		return err
	}
	if before {
		return errors.New("the database holds the tables of an earlier facts-inventory; give an empty database, and the hosts send their records again")
	}
	return nil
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
