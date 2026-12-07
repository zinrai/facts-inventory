package main

import (
	"context"
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// batchHosts is how many waiting hosts are made searchable at once. In a
// set, not one by one: an object that hundreds of hosts have is looked up
// and counted once for all of them. A new host took 23 ms in sets of
// 100, about 19 in sets of 500, and no less in sets of 2000, while the
// search sees none of a set until all of it is written.
const batchHosts = 500

// changedRecord is a record whose data is not what the search holds of
// it, with the objects in it.
type changedRecord struct {
	of      recordOf
	hash    []byte
	objects []object
}

// indexedRecord is what the search holds of a record that changed, or of
// one that is gone with its host.
type indexedRecord struct {
	of      recordOf
	objects []int64
	gone    bool
}

// indexBatch makes the records of the hosts that waited longest
// searchable, and takes out of the search those of hosts that were
// deleted: a host that was patched drops out of the search for the
// vulnerable version. All in tx, so that a search sees every host of the
// batch as it was or as it is. It returns how many hosts they were.
func indexBatch(ctx context.Context, tx pgx.Tx) (int, error) {
	seqs, hosts, err := readWaiting(ctx, tx)
	if err != nil || len(seqs) == 0 {
		return 0, err
	}
	changed, err := readChanged(ctx, tx, hosts)
	if err != nil {
		return 0, err
	}
	had, err := readIndexed(ctx, tx, hosts)
	if err != nil {
		return 0, err
	}
	ids, err := storeObjects(ctx, tx, changed)
	if err != nil {
		return 0, err
	}
	if err := planLinks(changed, had, ids).write(ctx, tx); err != nil {
		return 0, err
	}
	if err := writeIndexed(ctx, tx, changed, had, ids); err != nil {
		return 0, err
	}
	// The rows that were read, not every row of these hosts: one added
	// since is of a record this batch did not read.
	_, err = tx.Exec(ctx, `DELETE FROM waiting WHERE seq = ANY($1)`, seqs)
	return len(hosts), err
}

func readWaiting(ctx context.Context, tx pgx.Tx) ([]int64, []int64, error) {
	rows, err := tx.Query(ctx, `SELECT seq, host_id FROM waiting ORDER BY seq LIMIT $1`, batchHosts)
	if err != nil {
		return nil, nil, err
	}
	var seqs, hosts []int64
	var seq, host int64
	_, err = pgx.ForEachRow(rows, []any{&seq, &host}, func() error {
		seqs, hosts = append(seqs, seq), append(hosts, host)
		return nil
	})
	slices.Sort(hosts)
	return seqs, slices.Compact(hosts), err
}

// readChanged reads the records of the hosts that are not what the search
// holds of them. Only those: of a host that was patched, the record of
// its packages and not the seven others.
func readChanged(ctx context.Context, tx pgx.Tx, hosts []int64) ([]changedRecord, error) {
	rows, err := tx.Query(ctx, `
SELECT l.host_id, l.producer, l.kind, l.data_hash, l.line
FROM latest l LEFT JOIN indexed i ON i.host_id = l.host_id AND i.producer = l.producer AND i.kind = l.kind
WHERE l.host_id = ANY($1) AND i.hash IS DISTINCT FROM l.data_hash`, hosts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (changedRecord, error) {
		var c changedRecord
		var line []byte
		if err := row.Scan(&c.of.host, &c.of.producer, &c.of.kind, &c.hash, &line); err != nil {
			return c, err
		}
		c.objects = objectsOfLine(c.of, line)
		return c, nil
	})
}

// objectsOfLine are the objects of a record. One that cannot be read
// gives its host nothing to find, and is told: the records are checked
// as they arrive, and one that slipped through must not keep every other
// host from being made searchable.
func objectsOfLine(of recordOf, line []byte) []object {
	data, err := dataOf(line)
	if err != nil {
		log.Printf("the record of kind %s of %s of host %d cannot be read, and nothing of it is searched: %v", of.kind, of.producer, of.host, err)
		return nil
	}
	return indexedObjects(of.producer, of.kind, data)
}

func readIndexed(ctx context.Context, tx pgx.Tx, hosts []int64) (map[recordOf]indexedRecord, error) {
	rows, err := tx.Query(ctx, `
SELECT i.host_id, i.producer, i.kind, i.objects, l.host_id IS NULL
FROM indexed i LEFT JOIN latest l ON l.host_id = i.host_id AND l.producer = i.producer AND l.kind = i.kind
WHERE i.host_id = ANY($1) AND l.data_hash IS DISTINCT FROM i.hash`, hosts)
	if err != nil {
		return nil, err
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (indexedRecord, error) {
		var r indexedRecord
		err := row.Scan(&r.of.host, &r.of.producer, &r.of.kind, &r.objects, &r.gone)
		return r, err
	})
	had := map[recordOf]indexedRecord{}
	for _, r := range records {
		had[r.of] = r
	}
	return had, err
}

// writeIndexed notes what the search now holds of each record: the
// objects of those that changed, and nothing of those that are gone.
func writeIndexed(ctx context.Context, tx pgx.Tx, changed []changedRecord, had map[recordOf]indexedRecord, ids map[objectKey]int64) error {
	var is, gone indexedRows
	for _, c := range changed {
		is.add(c.of, c.hash, idsOf(c, ids))
	}
	for _, r := range had {
		if r.gone {
			gone.add(r.of, nil, nil)
		}
	}
	if _, err := tx.Exec(ctx, `
DELETE FROM indexed i USING unnest($1::bigint[], $2::text[], $3::text[]) AS t(h, p, k)
WHERE i.host_id = t.h AND i.producer = t.p AND i.kind = t.k`, gone.hosts, gone.producers, gone.kinds); err != nil {
		return err
	}
	// The objects as the text of a list each: lists of different lengths
	// do not go into one array.
	_, err := tx.Exec(ctx, `
INSERT INTO indexed (host_id, producer, kind, hash, objects)
SELECT h, p, k, hash, objects::bigint[]
FROM unnest($1::bigint[], $2::text[], $3::text[], $4::bytea[], $5::text[]) AS t(h, p, k, hash, objects)
ON CONFLICT (host_id, producer, kind) DO UPDATE SET hash = EXCLUDED.hash, objects = EXCLUDED.objects`,
		is.hosts, is.producers, is.kinds, is.hashes, is.objects)
	return err
}

type indexedRows struct {
	hosts            []int64
	producers, kinds []string
	hashes           [][]byte
	objects          []string
}

func (rs *indexedRows) add(of recordOf, hash []byte, objects []int64) {
	rs.hosts, rs.producers, rs.kinds = append(rs.hosts, of.host), append(rs.producers, of.producer), append(rs.kinds, of.kind)
	rs.hashes, rs.objects = append(rs.hashes, hash), append(rs.objects, listText(objects))
}

// listText is a list of numbers as PostgreSQL writes one.
func listText(ids []int64) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	b.WriteByte('}')
	return b.String()
}
