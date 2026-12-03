package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// searchLimit bounds the rows a search returns. A value such as
// "install ok installed" is in nearly every package of every host; past
// this many rows a person narrows the search rather than reads on.
const searchLimit = 500

// searchRow is what the hosts that sent the value have in common: an
// object, or, for objects each of which only one host has (a server's
// system board, a disk), the object without the properties every host has
// its own of (serial, UUID). perHost names those properties.
type searchRow struct {
	Producer string
	Kind     string
	Object   node
	PerHost  []string
	Hosts    int
	q        string
	prefix   bool
}

type namedHost struct {
	MachineID string
	Host      string
}

// Objects by a value of theirs, through object_values. A prefix is a range:
// in the C collation every string that starts with $1 sorts from $1 up to
// $1 followed by the highest code point.
const (
	valueIs         = `SELECT object_id FROM object_values WHERE value = $1`
	valueStartsWith = `SELECT object_id FROM object_values WHERE value >= $1 AND value < $1 || chr(1114111)`
)

// foldOver is how many objects of one shape, each of a single host, may
// match before their differing properties are folded. Few such rows are
// read as they are; a version that differs between two hosts must stay on
// its rows, and from the data alone it cannot be told from a serial.
const foldOver = 10

// searchSQL groups the matched objects into rows. per_host finds, for each
// shape of object (its producer, kind and keys) whose matched objects, more
// than foldOver, each belong to a single host, the properties whose values
// mostly differ: those are what makes every host's object its own (a
// serial, a UUID), and grouping on them would give a row per host. By
// shape, not by kind: a kind holds objects of several shapes, such as
// hostfacts' net with its interfaces and its addresses, and an address
// every host shares (docker0's) must not keep their interfaces, each with
// its own MAC address, from folding. Mostly, not all: boards that report
// "Default string" for a serial are common.
const searchSQL = `
WITH m AS (
    SELECT o.id, o.producer, o.kind, o.obj, o.written, count(*) AS hosts,
           (SELECT array_agg(k ORDER BY k) FROM jsonb_object_keys(o.obj) AS k) AS shape
    FROM objects o JOIN host_objects h ON h.object_id = o.id
    WHERE o.id IN (%s)
    GROUP BY o.id
),
single AS (
    SELECT producer, kind, shape FROM m GROUP BY 1, 2, 3 HAVING bool_and(hosts = 1) AND count(*) > $3
),
per_host AS (
    SELECT producer, kind, shape, array_agg(key ORDER BY key) AS keys FROM (
        SELECT m.producer, m.kind, m.shape, e.key
        FROM m JOIN single USING (producer, kind, shape), jsonb_each(m.obj) AS e
        GROUP BY 1, 2, 3, 4
        HAVING count(DISTINCT e.value) * 2 > count(*)
    ) k GROUP BY 1, 2, 3
)
SELECT m.producer, m.kind, coalesce(p.keys, '{}'), min(m.written), count(DISTINCT h.machine_id) AS hosts
FROM m JOIN host_objects h ON h.object_id = m.id
LEFT JOIN per_host p ON p.producer = m.producer AND p.kind = m.kind AND p.shape = m.shape
GROUP BY m.producer, m.kind, coalesce(p.keys, '{}'), m.obj - coalesce(p.keys, '{}')
ORDER BY 1, 2, hosts DESC, 4
LIMIT $2`

// search returns what the hosts that have a string value equal to q, or
// starting with it, have in common, by producer and kind, the most common
// first. The second result tells whether the limit cut the list.
func (s *store) search(ctx context.Context, q string, prefix bool) ([]searchRow, bool, error) {
	byValue := valueIs
	if prefix {
		byValue = valueStartsWith
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(searchSQL, byValue), q, searchLimit+1, foldOver)
	if err != nil {
		return nil, false, err
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (searchRow, error) {
		r := searchRow{q: q, prefix: prefix}
		var written string
		if err := row.Scan(&r.Producer, &r.Kind, &r.PerHost, &written, &r.Hosts); err != nil {
			return r, err
		}
		n, err := parseNode([]byte(written))
		r.Object = n.without(r.PerHost)
		return r, err
	})
	if err != nil {
		return nil, false, err
	}
	if len(found) > searchLimit {
		return found[:searchLimit], true, nil
	}
	return found, false, nil
}

func (s *store) searchHosts(ctx context.Context, q string, prefix bool) ([]namedHost, error) {
	cond := `host COLLATE "C" = $1`
	if prefix {
		cond = `host COLLATE "C" >= $1 AND host COLLATE "C" < $1 || chr(1114111)`
	}
	rows, err := s.pool.Query(ctx, `
SELECT DISTINCT machine_id, host FROM latest WHERE `+cond+`
ORDER BY host, machine_id LIMIT $2`, q, searchLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (namedHost, error) {
		var h namedHost
		err := row.Scan(&h.MachineID, &h.Host)
		return h, err
	})
}

func (n node) without(keys []string) node {
	if len(keys) == 0 {
		return n
	}
	out := node{kind: n.kind}
	for _, m := range n.members {
		if !slices.Contains(keys, m.Key) {
			out.members = append(out.members, m)
		}
	}
	return out
}

func (s *store) hostCount(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT machine_id) FROM latest`).Scan(&n)
	return n, err
}

func (r searchRow) IsPerHost(column string) bool {
	return slices.Contains(r.PerHost, column)
}
