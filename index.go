package main

import (
	"context"

	"github.com/jackc/pgx/v5"
)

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
