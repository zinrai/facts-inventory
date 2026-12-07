package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A transaction holds a lock on one table of the search index and takes
// one on another, as making records searchable does, while a second
// facts-inventory starts on the same database.
func TestStartingBesideARequestInFlightFailsNeither(t *testing.T) {
	config := mustSchema(t)
	s := mustOpen(t, config)
	ctx := context.Background()
	request := mustBegin(t, s, pgx.TxOptions{})
	mustExec(t, request, "LOCK TABLE object_values IN ROW EXCLUSIVE MODE")

	started := make(chan error, 1)
	go func() { started <- startAndStop(config) }()
	mustWaitForLock(t, s)
	_, err := request.Exec(ctx, "LOCK TABLE host_objects IN ROW EXCLUSIVE MODE")
	if err == nil {
		err = request.Commit(ctx)
	}

	if err != nil {
		t.Errorf("the request in flight failed: %v", err)
	}
	if err := <-started; err != nil {
		t.Errorf("the start failed: %v", err)
	}
}

func TestTablesOfAnEarlierFactsInventoryStopTheStart(t *testing.T) {
	config := mustSchema(t)
	before := mustOpenPool(t, config)
	mustExec(t, before, "CREATE TABLE latest (machine_id text, producer text, kind text)")

	s, err := openStore(context.Background(), config.Copy())

	if err == nil {
		s.close()
		t.Error("the start went on over a table that keeps records by machine_id")
	}
}

func startAndStop(config *pgxpool.Config) error {
	s, err := openStore(context.Background(), config.Copy())
	if err == nil {
		s.close()
	}
	return err
}

// mustOpenPool connects without a store, which would make its tables.
func mustOpenPool(t *testing.T, config *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(context.Background(), config.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
