package main

import (
	"context"
	"crypto/sha256"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// longestValue is the longest string value, in bytes, that is findable.
// A longer one is kept in its record and is not searched for: a B-tree
// entry holds about 2700 bytes, and nobody types a licence text into a
// search.
const longestValue = 1024

// objectKey tells an object from every other, for every host that has
// it: a hash of its producer, its kind and itself with its members in
// key order. Worked out here, not by PostgreSQL from a jsonb: found by
// a plain index of 16 bytes, and nothing has to parse the object to look
// it up. SHA-256 cut to 16 bytes: two objects are taken for one only by
// a collision, which nobody can make for it.
type objectKey [16]byte

func keyOf(producer, kind string, o node) objectKey {
	sum := sha256.Sum256(o.appendJSON([]byte(producer+"\x00"+kind+"\x00"), true))
	return objectKey(sum[:16])
}

// object is an object of a record as the search keeps it: written is
// the object in the producer's key order, values what it is found by.
type object struct {
	key     objectKey
	written string
	values  []string
}

// indexedObjects returns the objects in the data of a record that a
// search can find: a package, a disk, a BIOS. Each as it was written,
// whole: nothing is taken out of an object to make two of them alike, as
// a serial would have to be for two servers of one model. Which
// properties tell one piece of hardware from another is what a kind's
// data means, and nothing before a consumer of that kind knows it.
//
// An object without a value to find it by, such as the whole data of
// dpkg, which only holds the packages, or one that counts the CPUs beside
// their list, is left out: it would be stored for every host to be found
// by none. Each once.
func indexedObjects(producer, kind string, data node) []object {
	byKey := map[objectKey]object{}
	data.walk(func(o node) {
		values := findable(o.texts())
		if len(values) == 0 {
			return
		}
		key := keyOf(producer, kind, o)
		byKey[key] = object{key: key, written: o.jsonText(), values: values}
	})
	return slices.Collect(maps.Values(byKey))
}

// findable are the values a search can ask for, each once. Not one over
// longestValue; not one with a NUL, which PostgreSQL keeps in no text.
func findable(texts []string) []string {
	var values []string
	for _, v := range texts {
		if len(v) <= longestValue && !strings.Contains(v, "\x00") {
			values = append(values, v)
		}
	}
	slices.Sort(values)
	return slices.Compact(values)
}

type newObject struct {
	object
	producer, kind string
}

// storeObjects stores the objects of the records that are not stored
// yet, with their values, and returns the number of every object of the
// batch.
func storeObjects(ctx context.Context, tx pgx.Tx, changed []changedRecord) (map[objectKey]int64, error) {
	distinct := distinctObjects(changed)
	ids := map[objectKey]int64{}
	if err := readObjectIDs(ctx, tx, `SELECT key, id FROM objects WHERE key = ANY($1)`, []any{keysOf(distinct)}, ids); err != nil {
		return nil, err
	}
	var unknown []newObject
	for _, o := range distinct {
		if _, known := ids[o.key]; !known {
			unknown = append(unknown, o)
		}
	}
	if err := insertObjects(ctx, tx, unknown, ids); err != nil {
		return nil, err
	}
	return ids, insertValues(ctx, tx, unknown, ids)
}

func distinctObjects(changed []changedRecord) []newObject {
	seen := map[objectKey]bool{}
	var distinct []newObject
	for _, c := range changed {
		distinct = appendUnseen(distinct, seen, c)
	}
	return distinct
}

func appendUnseen(distinct []newObject, seen map[objectKey]bool, c changedRecord) []newObject {
	for _, o := range c.objects {
		if !seen[o.key] {
			seen[o.key] = true
			distinct = append(distinct, newObject{o, c.of.producer, c.of.kind})
		}
	}
	return distinct
}

func keysOf(objects []newObject) [][]byte {
	keys := make([][]byte, 0, len(objects))
	for _, o := range objects {
		keys = append(keys, o.key[:])
	}
	return keys
}

func readObjectIDs(ctx context.Context, tx pgx.Tx, query string, args []any, into map[objectKey]int64) error {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	var key []byte
	var id int64
	_, err = pgx.ForEachRow(rows, []any{&key, &id}, func() error {
		into[objectKey(key)] = id
		return nil
	})
	return err
}

// insertObjects stores the objects, of no host yet: countHosts counts
// their hosts as it does those of every other object, in the same
// transaction.
func insertObjects(ctx context.Context, tx pgx.Tx, objects []newObject, into map[objectKey]int64) error {
	var producers, kinds, written []string
	for _, o := range objects {
		producers, kinds, written = append(producers, o.producer), append(kinds, o.kind), append(written, o.written)
	}
	return readObjectIDs(ctx, tx, `
INSERT INTO objects (key, producer, kind, written, hosts)
SELECT k, p, kind, w, 0 FROM unnest($1::bytea[], $2::text[], $3::text[], $4::text[]) AS t(k, p, kind, w)
RETURNING key, id`, []any{keysOf(objects), producers, kinds, written}, into)
}

func insertValues(ctx context.Context, tx pgx.Tx, objects []newObject, ids map[objectKey]int64) error {
	var values []string
	var of []int64
	for _, o := range objects {
		values = append(values, o.values...)
		of = append(of, slices.Repeat([]int64{ids[o.key]}, len(o.values))...)
	}
	_, err := tx.Exec(ctx, `
INSERT INTO object_values (value, object_id, shared)
SELECT v, o, false FROM unnest($1::text[], $2::bigint[]) AS t(v, o)`, values, of)
	return err
}

func idsOf(c changedRecord, ids map[objectKey]int64) []int64 {
	is := make([]int64, 0, len(c.objects))
	for _, o := range c.objects {
		is = append(is, ids[o.key])
	}
	return is
}

// deleteObjects deletes the objects no host has any more, with their
// values. Not left with a count of 0: a server has objects of its own, a
// disk with its serial, and a fleet that replaces disks would keep every
// disk it ever had.
func deleteObjects(ctx context.Context, tx pgx.Tx, unused []int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM object_values WHERE object_id = ANY($1)`, unused); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM objects WHERE id = ANY($1)`, unused)
	return err
}
