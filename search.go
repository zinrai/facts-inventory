package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
)

// searchLimit bounds the rows a search returns. A value such as
// "install ok installed" is in nearly every package of every host; past
// this many rows a person narrows the search rather than reads on.
const searchLimit = 500

// searchRow is what the hosts that sent the value have in common: an
// object, without the properties every host has its own of (a serial, a
// UUID), which perHost names. Hosts is how many have it, or, when only
// their own values matched, how many of them have one that did.
type searchRow struct {
	Producer string
	Kind     string
	Object   node
	PerHost  []string
	Hosts    int
	q        string
	match    match
}

// matchBy are the ways to match a value, as conditions on a column named
// value. A prefix is a range: in the C collation every string that starts
// with $1 sorts from $1 up to $1 followed by the highest code point. What
// contains $1 has no such range and reads every value. LIKE, not strpos:
// a trigram index, when that takes too long, answers LIKE and nothing
// else changes.
var matchBy = map[match]string{
	matchIs:       `value = $1`,
	matchPrefix:   `value >= $1 AND value < $1 || chr(1114111)`,
	matchContains: `value LIKE ` + likeContaining,
}

// searchSQL finds objects two ways. shared: by a value the hosts that
// have the object have in common, with the count kept in objects; all of
// those hosts have the value. own: by a value each host has of its own,
// counted here, as only some of the object's hosts may have one that
// matches: the hosts of one network, of all that have such an interface.
// An object found both ways is all of its hosts'.
const searchSQL = `
WITH shared AS (
    SELECT o.id, o.hosts FROM objects o
    WHERE o.id IN (SELECT object_id FROM object_values WHERE %[1]s) AND o.hosts > 0
), own AS (
    SELECT object_id AS id, count(DISTINCT host_id) AS hosts FROM own_values WHERE %[1]s GROUP BY object_id
), found AS (
    SELECT id, hosts FROM shared
    UNION ALL
    SELECT id, hosts FROM own WHERE id NOT IN (SELECT id FROM shared)
)
SELECT o.producer, o.kind, o.per_host, o.written, f.hosts
FROM found f JOIN objects o ON o.id = f.id
ORDER BY o.producer, o.kind, f.hosts DESC, o.written
LIMIT $2`

// search returns what the hosts that have a string value matching q have
// in common, by producer and kind, the most common first. The second
// result tells whether the limit cut the list.
func (s *store) search(ctx context.Context, q string, m match) ([]searchRow, bool, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(searchSQL, matchBy[m]), q, searchLimit+1)
	if err != nil {
		return nil, false, err
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (searchRow, error) {
		r := searchRow{q: q, match: m}
		var written string
		if err := row.Scan(&r.Producer, &r.Kind, &r.PerHost, &written, &r.Hosts); err != nil {
			return r, err
		}
		var err error
		r.Object, err = parseNode([]byte(written))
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

// getSearch answers what the hosts that have a value have in common:
// GET /api/search?q=VALUE[&match=prefix|contains]. A row's found is the URL of its
// hosts, for a client to follow as it is: what makes a row may change.
func getSearch(w http.ResponseWriter, r *http.Request, s *store, scans scans) {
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
	isScan := m != matchIs
	if !scans.enter(isScan) {
		busy(w)
		return
	}
	defer scans.leave(isScan)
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
