package main

import (
	"context"
	"testing"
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
	mustWaitForLock(t, s, "SELECT count(*) FROM pg_locks WHERE relation = 'object_values'::regclass AND NOT granted")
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
