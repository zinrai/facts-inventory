package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schemaSQL string

// store keeps the newest record of each producer and kind of a host in
// PostgreSQL; see schema.sql.
type store struct {
	pool *pgxpool.Pool
}

type addResult struct {
	stored, notNewer int
}

type hostSummary struct {
	MachineID       string     `json:"machine_id"`
	Host            string     `json:"host"`
	LastGeneratedAt time.Time  `json:"last_generated_at"`
	LastReceivedAt  time.Time  `json:"last_received_at"`
	Records         int        `json:"records"`
	OldestRecord    recordTime `json:"oldest_record"`
}

var errNoHost = errors.New("no such host")

func openStore(ctx context.Context, config *pgxpool.Config) (*store, error) {
	// No JIT, for these connections alone: PostgreSQL compiles a query it
	// takes for costly, as the search's, and compiling takes a second
	// where running takes a tenth.
	config.ConnConfig.RuntimeParams["jit"] = "off"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	// The schema on every start, not a migration tool: there is one version
	// of it, and it only creates what is missing.
	if _, err := pool.Exec(ctx, schemaSQL); err != nil {
		pool.Close()
		return nil, err
	}
	s := &store{pool: pool}
	n, err := s.indexUncovered(ctx)
	if err != nil {
		pool.Close()
		return nil, err
	}
	if n > 0 {
		log.Printf("indexed %d records for search", n)
	}
	return s, nil
}

func (s *store) close() {
	s.pool.Close()
}

// add stores the records of one request in one transaction: a host is never
// stored half updated, and a request that fails stores nothing.
func (s *store) add(ctx context.Context, records []record) (addResult, error) {
	var res addResult
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		res, err = addRecords(ctx, tx, records)
		return err
	})
	return res, err
}

func addRecords(ctx context.Context, tx pgx.Tx, records []record) (addResult, error) {
	var res addResult
	for _, r := range records {
		replaced, err := addRecord(ctx, tx, r)
		if err != nil {
			return addResult{}, err
		}
		if replaced {
			res.stored++
		} else {
			res.notNewer++
		}
	}
	return res, nil
}

// upsertLatest replaces a record only with a newer one: a record whose
// generated_at is not after the stored one's is a resend or an older file.
// In the statement, not checked before it: two requests about a producer
// and kind never seen before find no row to compare with.
const upsertLatest = `
INSERT INTO latest AS l (machine_id, producer, kind, host, generated_at, received_at, line, data)
VALUES ($1, $2, $3, $4, $5, now(), $6, $7::jsonb)
ON CONFLICT (machine_id, producer, kind) DO UPDATE
SET host = EXCLUDED.host, generated_at = EXCLUDED.generated_at, received_at = EXCLUDED.received_at,
    line = EXCLUDED.line, data = EXCLUDED.data
WHERE l.generated_at < EXCLUDED.generated_at`

// noteArrival records that the stored record arrived again. A resend
// changes no record but is an arrival: a producer that broke leaves its old
// file to be sent every day, and only then does its record show as
// generated long ago but received now, not as a host that sends no more.
const noteArrival = `
UPDATE latest SET received_at = now()
WHERE machine_id = $1 AND producer = $2 AND kind = $3 AND generated_at = $4`

// addRecord reports whether the record was stored. The search index is
// rebuilt only when data changed: hosts resend unchanged facts every day.
func addRecord(ctx context.Context, tx pgx.Tx, r record) (bool, error) {
	// Microseconds, as PostgreSQL keeps them: a finer generated_at would
	// otherwise look newer than itself once stored.
	at := r.At.Truncate(time.Microsecond)
	var prevAt time.Time
	var sameData bool
	err := tx.QueryRow(ctx,
		`SELECT generated_at, data = $4::jsonb FROM latest WHERE machine_id = $1 AND producer = $2 AND kind = $3 FOR UPDATE`,
		r.MachineID, r.Producer, r.Kind, string(r.Data)).Scan(&prevAt, &sameData)
	known := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if known && !at.After(prevAt) {
		_, err := tx.Exec(ctx, noteArrival, r.MachineID, r.Producer, r.Kind, at)
		return false, err
	}
	tag, err := tx.Exec(ctx, upsertLatest, r.MachineID, r.Producer, r.Kind, r.Host, at, string(r.line), string(r.Data))
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if known && sameData {
		return true, nil
	}
	return true, indexRecord(ctx, tx, r)
}

// insertObjects stores the objects not stored yet, with their string
// values, a list's items included: lax mode unwraps a list.
const insertObjects = `
WITH new AS (
    INSERT INTO objects (producer, kind, obj, written)
    SELECT $1, $2, w::jsonb, w FROM unnest($3::text[]) AS w
    ON CONFLICT DO NOTHING
    RETURNING id, obj
)
INSERT INTO object_values (value, object_id)
SELECT v #>> '{}', new.id FROM new, jsonb_path_query(new.obj, '$.* ? (@.type() == "string")') AS v
ON CONFLICT DO NOTHING`

const linkObjects = `
INSERT INTO host_objects (machine_id, producer, kind, object_id)
SELECT $1, $2, $3, id FROM objects
WHERE producer = $2 AND kind = $3 AND md5(obj::text) IN (SELECT md5(w::jsonb::text) FROM unnest($4::text[]) AS w)
ON CONFLICT DO NOTHING`

// indexRecord makes the record's objects searchable, and those it no
// longer has unsearchable for its host: a host that was patched drops out
// of the search for the vulnerable version.
func indexRecord(ctx context.Context, tx pgx.Tx, r record) error {
	data, err := parseNode(r.Data)
	if err != nil {
		return err
	}
	objects := searchableObjects(data)
	if _, err := tx.Exec(ctx, insertObjects, r.Producer, r.Kind, objects); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM host_objects WHERE machine_id = $1 AND producer = $2 AND kind = $3`,
		r.MachineID, r.Producer, r.Kind); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, linkObjects, r.MachineID, r.Producer, r.Kind, objects)
	return err
}

// indexUncovered indexes the records the search index does not cover, such
// as those stored before it existed. One transaction per record, not one
// for all: thousands of hosts would hold one lock for minutes.
func (s *store) indexUncovered(ctx context.Context) (int, error) {
	rows, err := s.pool.Query(ctx, `
SELECT line FROM latest l
WHERE NOT EXISTS (SELECT 1 FROM host_objects h
                  WHERE h.machine_id = l.machine_id AND h.producer = l.producer AND h.kind = l.kind)`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return n, err
		}
		r, err := parseRecord([]byte(line))
		if err != nil {
			return n, err
		}
		if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return indexRecord(ctx, tx, r) }); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// hostsSQL summarizes the hosts. A host's name is the one in its newest
// record. Times are given, not a verdict on them: a host that sends no
// more is old in what it last sent, a broken producer whose old file is
// still sent only in its oldest record, and why is for a person to find
// out.
const hostsSQL = `
SELECT machine_id, host, last_generated_at, last_received_at, records,
       oldest_producer, oldest_kind, oldest_generated_at, oldest_received_at FROM (
    SELECT machine_id, (array_agg(host ORDER BY generated_at DESC))[1] AS host,
           max(generated_at) AS last_generated_at, max(received_at) AS last_received_at, count(*) AS records,
           (array_agg(producer ORDER BY generated_at, producer, kind))[1] AS oldest_producer,
           (array_agg(kind ORDER BY generated_at, producer, kind))[1] AS oldest_kind,
           min(generated_at) AS oldest_generated_at,
           (array_agg(received_at ORDER BY generated_at, producer, kind))[1] AS oldest_received_at
    FROM latest GROUP BY machine_id
) h WHERE %s ORDER BY %s`

// Hosts by name, compared as the search compares values.
const anyHost = `$1 = ''`

var hostsBy = map[match]string{
	matchIs:       `host COLLATE "C" = $1`,
	matchPrefix:   `host COLLATE "C" >= $1 AND host COLLATE "C" < $1 || chr(1114111)`,
	matchContains: `host COLLATE "C" LIKE ` + likeContaining,
}

// hostOrders are the orders the hosts can be asked in, by the name a
// client gives. An order is a question, not a column to sort by: oldest
// asks which hosts have a record that is no longer generated.
var hostOrders = map[string]string{
	"host":   `host, machine_id`,
	"oldest": `oldest_generated_at, host, machine_id`,
}

// hosts returns every host, or with a name those whose name matches it,
// in one of hostOrders.
func (s *store) hosts(ctx context.Context, name string, m match, order string) ([]hostSummary, error) {
	byName := anyHost
	if name != "" {
		byName = hostsBy[m]
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(hostsSQL, byName, hostOrders[order]), name)
	if err != nil {
		return nil, err
	}
	hosts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (hostSummary, error) {
		var h hostSummary
		o := &h.OldestRecord
		err := row.Scan(&h.MachineID, &h.Host, &h.LastGeneratedAt, &h.LastReceivedAt, &h.Records,
			&o.Producer, &o.Kind, &o.GeneratedAt, &o.ReceivedAt)
		// UTC, not the zone of the session: the records' times are in UTC.
		h.LastGeneratedAt, h.LastReceivedAt = h.LastGeneratedAt.UTC(), h.LastReceivedAt.UTC()
		o.GeneratedAt, o.ReceivedAt = o.GeneratedAt.UTC(), o.ReceivedAt.UTC()
		return h, err
	})
	return orEmpty(hosts), err
}

// hostDetail is a host with when each of its records was generated and
// received: a record as the host sent it cannot tell when it arrived.
type hostDetail struct {
	MachineID string       `json:"machine_id"`
	Host      string       `json:"host"`
	Records   []recordTime `json:"records"`
}

type recordTime struct {
	Producer    string    `json:"producer"`
	Kind        string    `json:"kind"`
	GeneratedAt time.Time `json:"generated_at"`
	ReceivedAt  time.Time `json:"received_at"`
}

func (s *store) host(ctx context.Context, machineID string) (hostDetail, error) {
	h := hostDetail{MachineID: machineID}
	rows, err := s.pool.Query(ctx, `
SELECT producer, kind, generated_at, received_at, first_value(host) OVER (ORDER BY generated_at DESC)
FROM latest WHERE machine_id = $1 ORDER BY producer, kind`, machineID)
	if err != nil {
		return h, err
	}
	h.Records, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordTime, error) {
		var t recordTime
		err := row.Scan(&t.Producer, &t.Kind, &t.GeneratedAt, &t.ReceivedAt, &h.Host)
		t.GeneratedAt, t.ReceivedAt = t.GeneratedAt.UTC(), t.ReceivedAt.UTC()
		return t, err
	})
	if err == nil && len(h.Records) == 0 {
		return h, errNoHost
	}
	return h, err
}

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
