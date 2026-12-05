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

// named tells whether the filter names what the records are of: one host,
// or one kind of one producer. Every record of every host is not given
// out: nothing is known that needs them all at once, and they are
// gigabytes.
func (f recordFilter) named() bool {
	return f.machineID != "" || (f.producer != "" && f.kind != "")
}

func (f recordFilter) everyHost() bool {
	return f.machineID == ""
}

// The records of one host, and those of one kind of every host. Two
// queries, not one with a condition for each case: PostgreSQL plans a
// prepared query once for every value, and "machine_id is not asked for,
// or is this one" reads every record to find those of one host.
const (
	recordsOfHost = `
SELECT l.line FROM latest l JOIN hosts s ON s.id = l.host_id
WHERE s.machine_id = $3 AND ($1 = '' OR l.producer = $1) AND ($2 = '' OR l.kind = $2)
ORDER BY l.producer, l.kind`
	recordsOfKind = `
SELECT l.line FROM latest l JOIN hosts s ON s.id = l.host_id
WHERE l.producer = $1 AND l.kind = $2 AND $3 = ''
ORDER BY s.machine_id`
)

func (f recordFilter) query() string {
	if f.everyHost() {
		return recordsOfKind
	}
	return recordsOfHost
}

// writeRecords writes the latest records as received, one a line, row by
// row: every record of thousands of hosts does not fit in memory.
func (s *store) writeRecords(ctx context.Context, w io.Writer, f recordFilter) error {
	rows, err := s.pool.Query(ctx, f.query(), f.producer, f.kind, f.machineID)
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
// GET /api/records?machine_id=ID or ?producer=P&kind=K. What it sends is
// what record.schema.json describes, so a client needs no other format.
func getRecords(w http.ResponseWriter, r *http.Request, s *store, scans scans) {
	q := r.URL.Query()
	f := recordFilter{q.Get("producer"), q.Get("kind"), q.Get("machine_id")}
	if !f.named() {
		http.Error(w, "machine_id, or producer and kind, is required", http.StatusBadRequest)
		return
	}
	isScan := f.everyHost()
	if !scans.enter(isScan) {
		busy(w)
		return
	}
	defer scans.leave(isScan)
	w.Header().Set("Content-Type", "application/jsonl")
	if err := s.writeRecords(r.Context(), unstalled{w}, f); err != nil {
		log.Printf("reading records: %v", err)
		// Aborted, not answered with 500: lines may be sent already, and a
		// body that only ends early would pass for every record there is.
		panic(http.ErrAbortHandler)
	}
}
