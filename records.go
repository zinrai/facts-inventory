package main

import (
	"context"
	"io"
	"log"
	"net/http"
)

// recordFilter narrows the records to a producer, a kind and a host; an
// empty property narrows nothing.
type recordFilter struct {
	producer, kind, machineID string
}

// writeRecords writes the latest records as received, one a line, row by
// row: every record of thousands of hosts does not fit in memory.
func (s *store) writeRecords(ctx context.Context, w io.Writer, f recordFilter) error {
	rows, err := s.pool.Query(ctx, `
SELECT line FROM latest
WHERE ($1 = '' OR producer = $1) AND ($2 = '' OR kind = $2) AND ($3 = '' OR machine_id = $3)
ORDER BY machine_id, producer, kind`, f.producer, f.kind, f.machineID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var line []byte
		if err := rows.Scan(&line); err != nil {
			return err
		}
		if _, err := w.Write(append(line, '\n')); err != nil {
			return err
		}
	}
	return rows.Err()
}

// getRecords answers the latest records as received, one a line:
// GET /api/records[?producer=P][&kind=K][&machine_id=ID]. What it sends is
// what record.schema.json describes, so a client needs no other format.
func getRecords(w http.ResponseWriter, r *http.Request, s *store) {
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/jsonl")
	err := s.writeRecords(r.Context(), w, recordFilter{q.Get("producer"), q.Get("kind"), q.Get("machine_id")})
	if err != nil {
		log.Printf("reading records: %v", err)
		// Aborted, not answered with 500: lines may be sent already, and a
		// body that only ends early would pass for every record there is.
		panic(http.ErrAbortHandler)
	}
}
