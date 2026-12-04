package main

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

// machineIDs are the hosts of the records, each once, in one order for
// every request: two requests that lock the same hosts then never wait
// for each other.
func machineIDs(records []record) []string {
	ids := make([]string, 0, len(records))
	for _, r := range records {
		ids = append(ids, r.MachineID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// lockHosts makes the requests about a host take turns, until the
// transaction ends. Without it two requests that arrive together, as the
// files of two producers do, each summarize the host without the other's
// record, and the summary of the one that commits last stays. An advisory
// lock, not the host's row in hosts: a host that sends for the first time
// has none.
func lockHosts(ctx context.Context, tx pgx.Tx, ids []string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(m, 0)) FROM unnest($1::text[]) AS m`, ids)
	return err
}

// summarize makes the rows of hosts again from the records of the hosts.
// From every record of a host, not from the one that arrived: which record
// is the oldest, and how many there are, is not known from one. A host's
// name is the one in its newest record.
const summarize = `
INSERT INTO hosts (machine_id, host, last_generated_at, last_received_at, records,
                   oldest_producer, oldest_kind, oldest_generated_at, oldest_received_at)
SELECT machine_id, (array_agg(host ORDER BY generated_at DESC))[1],
       max(generated_at), max(received_at), count(*),
       (array_agg(producer ORDER BY generated_at, producer, kind))[1],
       (array_agg(kind ORDER BY generated_at, producer, kind))[1],
       min(generated_at),
       (array_agg(received_at ORDER BY generated_at, producer, kind))[1]
FROM latest WHERE machine_id = ANY($1) GROUP BY machine_id
ON CONFLICT (machine_id) DO UPDATE
SET host = EXCLUDED.host, last_generated_at = EXCLUDED.last_generated_at,
    last_received_at = EXCLUDED.last_received_at, records = EXCLUDED.records,
    oldest_producer = EXCLUDED.oldest_producer, oldest_kind = EXCLUDED.oldest_kind,
    oldest_generated_at = EXCLUDED.oldest_generated_at, oldest_received_at = EXCLUDED.oldest_received_at`

func summarizeHosts(ctx context.Context, tx pgx.Tx, ids []string) error {
	_, err := tx.Exec(ctx, summarize, ids)
	return err
}

// uncoveredBatch is how many hosts summarizeUncovered locks at a time.
const uncoveredBatch = 1000

// summarizeUncovered summarizes the hosts hosts does not cover, such as
// those whose records were stored before it existed. A batch of hosts per
// transaction, not one for all: the requests of every host would wait for
// it. After is where the last batch ended, so that each batch reads on
// from there, not past the hosts covered again.
func (s *store) summarizeUncovered(ctx context.Context) (int, error) {
	n, after := 0, ""
	for {
		rows, err := s.pool.Query(ctx, `
SELECT DISTINCT machine_id FROM latest l
WHERE machine_id > $1 AND NOT EXISTS (SELECT 1 FROM hosts h WHERE h.machine_id = l.machine_id)
ORDER BY machine_id LIMIT $2`, after, uncoveredBatch)
		if err != nil {
			return n, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(ids) == 0 {
			return n, err
		}
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return summarizeLocked(ctx, tx, ids) }); err != nil {
			return n, err
		}
		n, after = n+len(ids), ids[len(ids)-1]
	}
}

func summarizeLocked(ctx context.Context, tx pgx.Tx, ids []string) error {
	if err := lockHosts(ctx, tx, ids); err != nil {
		return err
	}
	return summarizeHosts(ctx, tx, ids)
}
