package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A request holds a lock on one table of the search index and takes one on
// another, as storing a record does, while a second facts-inventory starts
// on the same database.
func TestStartingBesideARequestInFlightFailsNeither(t *testing.T) {
	config := mustSchema(t)
	s := mustOpen(t, config)
	ctx := context.Background()
	request, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer request.Rollback(ctx)
	if _, err := request.Exec(ctx, "LOCK TABLE object_values IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	started := make(chan error, 1)
	go func() {
		second, err := openStore(ctx, config.Copy())
		if err == nil {
			second.close()
		}
		started <- err
	}()
	mustWaitForLock(t, s)
	_, err = request.Exec(ctx, "LOCK TABLE host_objects IN ROW EXCLUSIVE MODE")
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
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "CREATE TABLE latest (machine_id text, producer text, kind text)"); err != nil {
		t.Fatal(err)
	}

	s, err := openStore(ctx, config.Copy())

	if err == nil {
		s.close()
		t.Error("the start went on over a table that keeps records by machine_id")
	}
}
