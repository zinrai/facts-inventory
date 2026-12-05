package main

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

// longestValue is the longest string value, in bytes, that is findable.
// A longer one is kept in its record and is not searched for: a B-tree
// entry holds about 2700 bytes, a record with a longer value could not be
// stored at all, and nobody types a licence text into a search.
const longestValue = 1024

// insertObjects stores the objects not stored yet, with their string
// values, a list's items included: lax mode unwraps a list.
const insertObjects = `
WITH new AS (
    INSERT INTO objects (producer, kind, obj, written)
    SELECT p, k, w::jsonb, w
    FROM unnest($1::text[], $2::text[], $3::text[]) AS t(p, k, w)
    ON CONFLICT DO NOTHING
    RETURNING id, obj
)
INSERT INTO object_values (value, object_id)
SELECT v #>> '{}', new.id FROM new, jsonb_path_query(new.obj, '$.* ? (@.type() == "string")') AS v
WHERE octet_length(v #>> '{}') <= $4
ON CONFLICT DO NOTHING`

const objectIDs = `
SELECT t.n, o.id
FROM unnest($1::text[], $2::text[], $3::text[]) WITH ORDINALITY AS t(p, k, w, n)
JOIN objects o ON o.producer = t.p AND o.kind = t.k AND md5(o.obj::text) = md5(t.w::jsonb::text)`

// linkedObjects are the objects a host has by a record: those of the
// record's producer and kind.
const linkedObjects = `
SELECT h.object_id FROM host_objects h JOIN objects o ON o.id = h.object_id
WHERE h.host_id = $1 AND o.producer = $2 AND o.kind = $3`

const linkObjects = `
INSERT INTO host_objects (host_id, object_id)
SELECT $1, id FROM unnest($2::bigint[]) AS t(id)
ON CONFLICT DO NOTHING`

// countHostsSQL moves the count of each object by what the request adds
// and takes away, and answers the count before and after. Summed first:
// two hosts of one request that lose the same object take it down by two.
const countHostsSQL = `
UPDATE objects o SET hosts = o.hosts + d.n
FROM (SELECT id, sum(n)::integer AS n FROM unnest($1::bigint[], $2::integer[]) AS t(id, n) GROUP BY id) d
WHERE o.id = d.id
RETURNING o.id, o.hosts - d.n, o.hosts`

// indexing is a record that is to be made searchable for its host. keys
// are its objects as the search index tells them apart.
type indexing struct {
	host   int64
	record record
	keys   []objectKey
}

// objectKey is what makes an object the same for every host that has it.
type objectKey struct {
	producer, kind, written string
}

func compareKeys(a, b objectKey) int {
	return cmp.Or(cmp.Compare(a.producer, b.producer), cmp.Compare(a.kind, b.kind), cmp.Compare(a.written, b.written))
}

// hostLinks is the objects a record gives its host, and gone those it
// takes away.
type hostLinks struct {
	host    int64
	objects []int64
	gone    []int64
}

// counts are the objects whose count of hosts a request moves, and by how
// much each time.
type counts struct {
	ids    []int64
	deltas []int32
}

func (c *counts) add(ids []int64, delta int32) {
	c.ids = append(c.ids, ids...)
	c.deltas = append(c.deltas, slices.Repeat([]int32{delta}, len(ids))...)
}

// plan is what a request changes: the links of each host, and the counts
// they move.
type plan struct {
	links []hostLinks
	moved counts
}

// storeAttempts is how often the objects of a request are stored before
// it fails. Once is enough but for an object another request deleted, as
// the last host that had it lost it, between its being found and its
// being locked. Hosts that gain and lose one object in turns, as fast as
// they can send, do that to one request in twenty, so ten times in a row
// is not expected of any; three were seen.
const storeAttempts = 10

// indexRecords makes the objects of the records searchable for their
// hosts, and those a host no longer has unsearchable for it: a host that
// was patched drops out of the search for the vulnerable version. In
// passes over the whole request, each in one order of the objects, not
// record by record: two requests that store or count the same objects,
// as two hosts with the same packages do, would otherwise each wait for
// what the other holds.
func indexRecords(ctx context.Context, tx pgx.Tx, changed []indexing) error {
	if err := takeObjects(changed); err != nil {
		return err
	}
	p, err := lockedPlan(ctx, tx, changed)
	if err != nil {
		return err
	}
	unused, err := countHosts(ctx, tx, p.moved)
	if err != nil {
		return err
	}
	for _, l := range p.links {
		if err := linkHost(ctx, tx, l); err != nil {
			return err
		}
	}
	return deleteObjects(ctx, tx, unused)
}

// lockedPlan stores the objects of the request, works out what it
// changes, and locks the objects whose count moves, in the order of their
// numbers, all those of the request at once: see indexRecords. Again
// when an object was deleted meanwhile: its number is then of no row,
// and it is stored anew.
func lockedPlan(ctx context.Context, tx pgx.Tx, changed []indexing) (plan, error) {
	for range storeAttempts {
		p, stored, err := planLinks(ctx, tx, changed)
		if err != nil {
			return p, err
		}
		locked, err := lockObjects(ctx, tx, p.moved.ids)
		if err != nil {
			return p, err
		}
		if stored && locked {
			return p, nil
		}
	}
	return plan{}, errors.New("the objects of the request were deleted as often as they were stored")
}

func planLinks(ctx context.Context, tx pgx.Tx, changed []indexing) (plan, bool, error) {
	var p plan
	ids, stored, err := storeObjects(ctx, tx, changed)
	if err != nil || !stored {
		return p, false, err
	}
	for _, c := range changed {
		l, came, err := linksOf(ctx, tx, c, ids)
		if err != nil {
			return p, false, err
		}
		p.moved.add(l.gone, -1)
		p.moved.add(came, 1)
		p.links = append(p.links, l)
	}
	return p, true, nil
}

func takeObjects(changed []indexing) error {
	for i, c := range changed {
		data, err := parseNode(c.record.Data)
		if err != nil {
			return err
		}
		changed[i].keys = keysOf(c.record, indexedObjects(data))
	}
	return nil
}

func keysOf(r record, written []string) []objectKey {
	var keys []objectKey
	for _, w := range written {
		keys = append(keys, objectKey{r.Producer, r.Kind, w})
	}
	return keys
}

// storeObjects stores the objects not stored yet and returns the number
// of every object of the request. The second result is false when one of
// them has none: it was there when it was to be stored, and deleted
// before its number was read.
func storeObjects(ctx context.Context, tx pgx.Tx, changed []indexing) (map[objectKey]int64, bool, error) {
	seen := map[objectKey]bool{}
	for _, c := range changed {
		maps.Insert(seen, maps.All(present(c.keys)))
	}
	keys := slices.SortedFunc(maps.Keys(seen), compareKeys)
	var producers, kinds, written []string
	for _, k := range keys {
		producers, kinds, written = append(producers, k.producer), append(kinds, k.kind), append(written, k.written)
	}
	if _, err := tx.Exec(ctx, insertObjects, producers, kinds, written, longestValue); err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(ctx, objectIDs, producers, kinds, written)
	if err != nil {
		return nil, false, err
	}
	byKey := map[objectKey]int64{}
	var n, id int64
	_, err = pgx.ForEachRow(rows, []any{&n, &id}, func() error {
		byKey[keys[n-1]] = id
		return nil
	})
	return byKey, len(byKey) == len(keys), err
}

func present(keys []objectKey) map[objectKey]bool {
	set := map[objectKey]bool{}
	for _, k := range keys {
		set[k] = true
	}
	return set
}

// linksOf is what the record gives its host and takes from it, and the
// objects the host did not have before. Two objects that differ only in
// how they are written are one object, and one link.
func linksOf(ctx context.Context, tx pgx.Tx, c indexing, ids map[objectKey]int64) (hostLinks, []int64, error) {
	has := map[int64]bool{}
	for _, k := range c.keys {
		has[ids[k]] = true
	}
	l := hostLinks{host: c.host, objects: slices.Sorted(maps.Keys(has))}
	had, err := queryIDs(ctx, tx, linkedObjects, c.host, c.record.Producer, c.record.Kind)
	if err != nil {
		return l, nil, err
	}
	l.gone = notIn(had, l.objects)
	return l, notIn(l.objects, had), nil
}

func queryIDs(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func notIn(ids, others []int64) []int64 {
	among := map[int64]bool{}
	for _, id := range others {
		among[id] = true
	}
	var missing []int64
	for _, id := range ids {
		if !among[id] {
			missing = append(missing, id)
		}
	}
	return missing
}

// lockObjects locks the objects in the order of their numbers, and tells
// whether every one of them was there to lock. A locked object stays: it
// is deleted only by the request that holds it.
func lockObjects(ctx context.Context, tx pgx.Tx, ids []int64) (bool, error) {
	distinct := slices.Compact(slices.Sorted(slices.Values(ids)))
	locked, err := queryIDs(ctx, tx, `SELECT id FROM objects WHERE id = ANY($1) ORDER BY id FOR UPDATE`, distinct)
	return len(locked) == len(distinct), err
}

// countHosts moves the count of hosts of the objects, which are locked,
// and marks the values of those a second host came to have. It returns
// the objects no host has any more.
func countHosts(ctx context.Context, tx pgx.Tx, moved counts) ([]int64, error) {
	rows, err := tx.Query(ctx, countHostsSQL, moved.ids, moved.deltas)
	if err != nil {
		return nil, err
	}
	var unused, shared []int64
	var id int64
	var before, after int
	_, err = pgx.ForEachRow(rows, []any{&id, &before, &after}, func() error {
		switch {
		case after == 0:
			unused = append(unused, id)
		case before <= 1 && after > 1:
			shared = append(shared, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE object_values SET shared = true WHERE object_id = ANY($1)`, shared)
	return unused, err
}

// linkHost writes which objects the host has.
func linkHost(ctx context.Context, tx pgx.Tx, l hostLinks) error {
	if _, err := tx.Exec(ctx, `DELETE FROM host_objects WHERE host_id = $1 AND object_id = ANY($2)`, l.host, l.gone); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, linkObjects, l.host, l.objects)
	return err
}

// deleteObjects deletes the objects no host has any more, with their
// values, once nothing links to them. Not left with a count of 0: a
// server has objects of its own, a disk with its serial, and a fleet
// that replaces disks would keep every disk it ever had. The request
// holds their locks, so no other counts on them: see lockedPlan.
func deleteObjects(ctx context.Context, tx pgx.Tx, unused []int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM object_values WHERE object_id = ANY($1)`, unused); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM objects WHERE id = ANY($1)`, unused)
	return err
}
