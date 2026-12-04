package main

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// summarize tells of the hosts from their records. From every record of a
// host, not from the one that arrived: which record is the oldest, and
// how many there are, is not known from one. A host's name is the one in
// its newest record.
const summarize = `
UPDATE hosts h
SET host = s.host, last_generated_at = s.last_generated_at, last_received_at = s.last_received_at,
    records = s.records, oldest_producer = s.oldest_producer, oldest_kind = s.oldest_kind,
    oldest_generated_at = s.oldest_generated_at, oldest_received_at = s.oldest_received_at
FROM (
    SELECT host_id, (array_agg(host ORDER BY generated_at DESC))[1] AS host,
           max(generated_at) AS last_generated_at, max(received_at) AS last_received_at, count(*) AS records,
           (array_agg(producer ORDER BY generated_at, producer, kind))[1] AS oldest_producer,
           (array_agg(kind ORDER BY generated_at, producer, kind))[1] AS oldest_kind,
           min(generated_at) AS oldest_generated_at,
           (array_agg(received_at ORDER BY generated_at, producer, kind))[1] AS oldest_received_at
    FROM latest WHERE host_id = ANY($1) GROUP BY host_id
) s
WHERE h.id = s.host_id`

func summarizeHosts(ctx context.Context, tx pgx.Tx, ids hostIDs) error {
	_, err := tx.Exec(ctx, summarize, ids.all())
	return err
}
