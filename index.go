package main

import (
	"cmp"
	"context"
	"encoding/json"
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
    INSERT INTO objects (producer, kind, obj, written, per_host)
    SELECT p, k, w::jsonb, w, ARRAY(SELECT jsonb_array_elements_text(names::jsonb))
    FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS t(p, k, w, names)
    ON CONFLICT DO NOTHING
    RETURNING id, obj
)
INSERT INTO object_values (value, object_id)
SELECT v #>> '{}', new.id FROM new, jsonb_path_query(new.obj, '$.* ? (@.type() == "string")') AS v
WHERE octet_length(v #>> '{}') <= $5
ON CONFLICT DO NOTHING`

const objectIDs = `
SELECT o.id
FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) WITH ORDINALITY AS t(p, k, w, names, n)
JOIN objects o ON o.producer = t.p AND o.kind = t.k AND md5(o.obj::text) = md5(t.w::jsonb::text)
              AND o.per_host = ARRAY(SELECT jsonb_array_elements_text(t.names::jsonb))
ORDER BY t.n`

// linkedObjects are the objects a host has by a record: those of the
// record's producer and kind.
const linkedObjects = `
SELECT h.object_id FROM host_objects h JOIN objects o ON o.id = h.object_id
WHERE h.host_id = $1 AND o.producer = $2 AND o.kind = $3`

const linkObjects = `
INSERT INTO host_objects (host_id, object_id)
SELECT $1, id FROM unnest($2::bigint[]) AS t(id)
ON CONFLICT DO NOTHING`

const insertOwnValues = `
INSERT INTO own_values (value, object_id, host_id)
SELECT v, o, $1 FROM unnest($2::text[], $3::bigint[]) AS t(v, o)
ON CONFLICT DO NOTHING`

// countHostsSQL moves the count of each object by what the request adds
// and takes away. Summed first: two hosts of one request that lose the
// same object take it down by two.
const countHostsSQL = `
UPDATE objects o SET hosts = o.hosts + d.n
FROM (SELECT id, sum(n)::integer AS n FROM unnest($1::bigint[], $2::integer[]) AS t(id, n) GROUP BY id) d
WHERE o.id = d.id`

// indexing is a record that is to be made searchable for its host. keys
// are its objects as the search index tells them apart, beside objects.
type indexing struct {
	host    int64
	record  record
	objects []indexedObject
	keys    []objectKey
}

// objectKey is what makes an object the same for every host that has it.
type objectKey struct {
	producer, kind, written, perHost string
}

func compareKeys(a, b objectKey) int {
	return cmp.Or(cmp.Compare(a.producer, b.producer), cmp.Compare(a.kind, b.kind),
		cmp.Compare(a.written, b.written), cmp.Compare(a.perHost, b.perHost))
}

// link is what a host has of an object: the string values of its own of
// the object's per-host properties, of every such object of the host.
type link struct {
	object int64
	own    []string
}

// hostLinks is what a record gives its host, and gone what it takes away.
type hostLinks struct {
	host  int64
	links []link
	gone  []int64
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
	ids, err := storeObjects(ctx, tx, changed)
	if err != nil {
		return err
	}
	var moved counts
	var all []hostLinks
	for _, c := range changed {
		l, came, err := linksOf(ctx, tx, c, ids)
		if err != nil {
			return err
		}
		moved.add(l.gone, -1)
		moved.add(came, 1)
		all = append(all, l)
	}
	if err := countHosts(ctx, tx, moved); err != nil {
		return err
	}
	for _, l := range all {
		if err := linkHost(ctx, tx, l); err != nil {
			return err
		}
	}
	return nil
}

func takeObjects(changed []indexing) error {
	for i, c := range changed {
		data, err := parseNode(c.record.Data)
		if err != nil {
			return err
		}
		changed[i].objects = indexedObjects(data, c.record.perHost())
		changed[i].keys, err = keysOf(c.record, changed[i].objects)
		if err != nil {
			return err
		}
	}
	return nil
}

func keysOf(r record, objects []indexedObject) ([]objectKey, error) {
	var keys []objectKey
	for _, o := range objects {
		names, err := json.Marshal(orEmpty(o.perHost))
		if err != nil {
			return nil, err
		}
		keys = append(keys, objectKey{r.Producer, r.Kind, o.written, string(names)})
	}
	return keys, nil
}

// storeObjects stores the objects not stored yet and returns the number
// of every object of the request.
func storeObjects(ctx context.Context, tx pgx.Tx, changed []indexing) (map[objectKey]int64, error) {
	seen := map[objectKey]bool{}
	for _, c := range changed {
		maps.Insert(seen, maps.All(present(c.keys)))
	}
	keys := slices.SortedFunc(maps.Keys(seen), compareKeys)
	var producers, kinds, written, perHost []string
	for _, k := range keys {
		producers, kinds = append(producers, k.producer), append(kinds, k.kind)
		written, perHost = append(written, k.written), append(perHost, k.perHost)
	}
	if _, err := tx.Exec(ctx, insertObjects, producers, kinds, written, perHost, longestValue); err != nil {
		return nil, err
	}
	ids, err := queryIDs(ctx, tx, objectIDs, producers, kinds, written, perHost)
	if err != nil {
		return nil, err
	}
	if len(ids) != len(keys) {
		return nil, errors.New("an object of the request was not stored")
	}
	byKey := map[objectKey]int64{}
	for i, k := range keys {
		byKey[k] = ids[i]
	}
	return byKey, nil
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
	own := map[int64][]string{}
	for i, k := range c.keys {
		own[ids[k]] = append(own[ids[k]], findable(c.objects[i].own)...)
	}
	l := hostLinks{host: c.host}
	for _, id := range slices.Sorted(maps.Keys(own)) {
		l.links = append(l.links, link{object: id, own: own[id]})
	}
	had, err := queryIDs(ctx, tx, linkedObjects, c.host, c.record.Producer, c.record.Kind)
	if err != nil {
		return l, nil, err
	}
	has := linkedIDs(l.links)
	l.gone = notIn(had, has)
	return l, notIn(has, had), nil
}

func queryIDs(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func linkedIDs(links []link) []int64 {
	var ids []int64
	for _, l := range links {
		ids = append(ids, l.object)
	}
	return ids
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

// countHosts moves the count of hosts of the objects. Their rows are
// locked in the order of their numbers first, all those of the request
// at once: see indexRecords.
func countHosts(ctx context.Context, tx pgx.Tx, moved counts) error {
	if len(moved.ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM objects WHERE id = ANY($1) ORDER BY id FOR UPDATE`, moved.ids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, countHostsSQL, moved.ids, moved.deltas)
	return err
}

// linkHost writes what the host has of each object, and makes its own
// values findable in place of those it had.
func linkHost(ctx context.Context, tx pgx.Tx, l hostLinks) error {
	if _, err := tx.Exec(ctx, `DELETE FROM host_objects WHERE host_id = $1 AND object_id = ANY($2)`, l.host, l.gone); err != nil {
		return err
	}
	var values []string
	var valueObjects []int64
	for _, link := range l.links {
		values = append(values, link.own...)
		valueObjects = append(valueObjects, slices.Repeat([]int64{link.object}, len(link.own))...)
	}
	ids := linkedIDs(l.links)
	if _, err := tx.Exec(ctx, linkObjects, l.host, ids); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM own_values WHERE host_id = $1 AND object_id = ANY($2)`, l.host, ids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, insertOwnValues, l.host, values, valueObjects)
	return err
}

// findable are the string values of a host's own that the search finds.
func findable(own []node) []string {
	var texts []string
	for _, o := range own {
		texts = append(texts, o.texts()...)
	}
	return slices.DeleteFunc(texts, func(text string) bool { return len(text) > longestValue })
}
