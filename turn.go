package main

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// idle is how long to wait before looking again when no host waited, or
// when another process had the turn.
const idle = time.Second

// The turn is taken by one process at a time, of all that run on the
// database: by a lock of the session, named by the table of those that
// wait. One, not several side by side: two batches would each wait for
// the counts of the objects every host has, in an order they would have
// to agree on, and delete objects under each other's feet.
const (
	takeTurn = `SELECT pg_try_advisory_lock('waiting'::regclass::oid::bigint)`
	giveTurn = `SELECT pg_advisory_unlock('waiting'::regclass::oid::bigint)`
)

// makeSearchable makes the records that wait searchable, batch after
// batch, until ctx is done. A batch that fails is tried again, not
// skipped: nothing a host can send is known to fail here, so what fails
// is the database, for every host alike. The search then falls behind
// and tells so; records are stored all the same.
func (s *store) makeSearchable(ctx context.Context) {
	for ctx.Err() == nil {
		n, err := s.indexOnce(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("making records searchable: %v", err)
		}
		if n == 0 || err != nil {
			pause(ctx, idle)
		}
	}
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// indexOnce makes one batch searchable when the turn is free, and returns
// how many hosts it was. The turn is taken before the transaction begins,
// not by its first statement: the batch reads the database as of one
// moment, and that moment must be after the batch before it ended.
func (s *store) indexOnce(ctx context.Context) (int, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()
	var mine bool
	if err := conn.QueryRow(ctx, takeTurn).Scan(&mine); err != nil || !mine {
		return 0, err
	}
	defer giveTurnBack(conn)
	var n int
	err = pgx.BeginTxFunc(ctx, conn, asOfOneMoment, func(tx pgx.Tx) error {
		var err error
		n, err = indexBatch(ctx, tx)
		return err
	})
	return n, err
}

// asOfOneMoment is how a batch reads the database: a record stored while
// it runs is not read by half of its statements. It has a row in waiting
// the batch did not read either, and is made searchable by the next.
var asOfOneMoment = pgx.TxOptions{IsoLevel: pgx.RepeatableRead}

// giveTurnBack ends the session when the lock cannot be given back: it
// goes with the session, and is never left with a connection in the pool.
// Not by the context of the batch, which may be done; within ten
// seconds, so that a database that answers no more does not hold up a
// stop.
func giveTurnBack(conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, giveTurn); err != nil {
		conn.Conn().Close(ctx)
	}
}
