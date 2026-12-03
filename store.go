package main

import (
	"context"
	_ "embed"
	"errors"
	"log"
	"regexp"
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
	MachineID       string    `json:"machine_id"`
	Host            string    `json:"host"`
	LastGeneratedAt time.Time `json:"last_generated_at"`
	LastReceivedAt  time.Time `json:"last_received_at"`
	Records         int       `json:"records"`
}

var errNoHost = errors.New("no such host")

var machineIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func openStore(ctx context.Context, config *pgxpool.Config) (*store, error) {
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

// hosts summarizes every host, by host name. A host's name is the one in its
// newest record. Both times are given, not a verdict on them: a host that
// sends no more is old in both, a broken producer whose old file is still
// sent only in the first, and why is for a person to find out.
func (s *store) hosts(ctx context.Context) ([]hostSummary, error) {
	rows, err := s.pool.Query(ctx, `
SELECT machine_id, (array_agg(host ORDER BY generated_at DESC))[1], max(generated_at), max(received_at), count(*)
FROM latest GROUP BY machine_id ORDER BY 2, 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (hostSummary, error) {
		var h hostSummary
		err := row.Scan(&h.MachineID, &h.Host, &h.LastGeneratedAt, &h.LastReceivedAt, &h.Records)
		// UTC, not the zone of the session: the records' times are in UTC.
		h.LastGeneratedAt, h.LastReceivedAt = h.LastGeneratedAt.UTC(), h.LastReceivedAt.UTC()
		return h, err
	})
}

type storedRecord struct {
	record
	ReceivedAt time.Time
}

func (s *store) hostRecords(ctx context.Context, machineID string) ([]storedRecord, error) {
	if !machineIDPattern.MatchString(machineID) {
		return nil, errNoHost
	}
	rows, err := s.pool.Query(ctx, `SELECT line, received_at FROM latest WHERE machine_id = $1 ORDER BY producer, kind`, machineID)
	if err != nil {
		return nil, err
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedRecord, error) {
		var line string
		var sr storedRecord
		if err := row.Scan(&line, &sr.ReceivedAt); err != nil {
			return sr, err
		}
		sr.record, err = parseRecord([]byte(line))
		return sr, err
	})
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, errNoHost
	}
	return records, nil
}
