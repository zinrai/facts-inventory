package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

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
	match    match
}

// valuesBy are the objects by a value of theirs, through object_values. A
// prefix is a range: in the C collation every string that starts with $1
// sorts from $1 up to $1 followed by the highest code point. What contains
// $1 has no such range and reads every value, about a second for those of
// 100000 hosts. LIKE, not strpos: a trigram index, when that second is too
// long, answers LIKE and nothing else changes.
var valuesBy = map[match]string{
	matchIs:       `SELECT object_id FROM object_values WHERE value = $1`,
	matchPrefix:   `SELECT object_id FROM object_values WHERE value >= $1 AND value < $1 || chr(1114111)`,
	matchContains: `SELECT object_id FROM object_values WHERE value LIKE ` + likeContaining,
}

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
//
// The objects are grouped into rows first, and the hosts of a row counted
// after, not the objects joined with their hosts and then grouped: a
// package every host has is one object, and joined it is a row per host,
// each carrying the object, to sort. For "install ok installed" on 5000
// hosts that took 35 seconds, and takes 0.2 this way. A row of one object
// has that object's hosts; only a folded row, of many objects, counts the
// distinct hosts among them.
// An object no host has any more, as after a host was patched or deleted,
// is left out: it stays in objects until it is cleaned up.
const searchSQL = `
WITH m AS (
    SELECT o.id, o.producer, o.kind, o.obj, o.written,
           (SELECT count(*) FROM host_objects h WHERE h.object_id = o.id) AS hosts,
           (SELECT array_agg(k ORDER BY k) FROM jsonb_object_keys(o.obj) AS k) AS shape
    FROM objects o
    WHERE o.id IN (%s) AND EXISTS (SELECT 1 FROM host_objects h WHERE h.object_id = o.id)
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
),
g AS (
    SELECT m.producer, m.kind, coalesce(p.keys, '{}') AS keys, min(m.written) AS written,
           array_agg(m.id) AS ids, sum(m.hosts) AS pairs
    FROM m LEFT JOIN per_host p ON p.producer = m.producer AND p.kind = m.kind AND p.shape = m.shape
    GROUP BY m.producer, m.kind, coalesce(p.keys, '{}'), m.obj - coalesce(p.keys, '{}')
)
SELECT producer, kind, keys, written,
       CASE WHEN cardinality(ids) = 1 THEN pairs
            ELSE (SELECT count(DISTINCT h.machine_id) FROM unnest(g.ids) AS i JOIN host_objects h ON h.object_id = i) END AS hosts
FROM g
ORDER BY 1, 2, hosts DESC, 4
LIMIT $2`

// search returns what the hosts that have a string value matching q have
// in common, by producer and kind, the most common first. The second
// result tells whether the limit cut the list.
func (s *store) search(ctx context.Context, q string, m match) ([]searchRow, bool, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(searchSQL, valuesBy[m]), q, searchLimit+1, foldOver)
	if err != nil {
		return nil, false, err
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (searchRow, error) {
		r := searchRow{q: q, match: m}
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

// searchAPI answers what the hosts that have a value have in common:
// GET /api/search?q=VALUE[&match=prefix|contains]. A row's found is the URL of its
// hosts, for a client to follow as it is: what makes a row may change.
func searchAPI(w http.ResponseWriter, r *http.Request, s *store) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		http.Error(w, "q is required", http.StatusBadRequest)
		return
	}
	m, err := parseMatch(r.URL.Query().Get("match"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := checkPart(q, m); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rows, truncated, err := s.search(r.Context(), q, m)
	if err != nil {
		serverError(w, "searching", err)
		return
	}
	type row struct {
		Producer string          `json:"producer"`
		Kind     string          `json:"kind"`
		Object   json.RawMessage `json:"object"`
		PerHost  []string        `json:"per_host"`
		Hosts    int             `json:"hosts"`
		Found    string          `json:"found"`
	}
	out := struct {
		Rows      []row `json:"rows"`
		Truncated bool  `json:"truncated"`
	}{Rows: []row{}, Truncated: truncated}
	for _, f := range rows {
		out.Rows = append(out.Rows, row{f.Producer, f.Kind, json.RawMessage(f.Object.JSON()), orEmpty(f.PerHost), f.Hosts, f.FoundURL()})
	}
	writeJSON(w, out)
}
