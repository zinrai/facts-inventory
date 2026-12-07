package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// searchLimit bounds the rows a search returns. A value such as
// "install ok installed" is in nearly every package of every host; past
// this many rows a person narrows the search rather than reads on.
const searchLimit = 500

// searchRow is an object the hosts sent that has the value, whole, and
// how many hosts sent the identical one.
type searchRow struct {
	Producer string
	Kind     string
	Object   node
	Hosts    int
}

// searchSQL finds the objects that have the value: every one several
// hosts have, and of those one host has only as many as a search
// answers. They all count 1, so which of them are answered does not
// change what comes first, and a value a million disks have is then read
// as 500 rows, not as a million.
const searchSQL = `
WITH found AS (
    SELECT object_id AS id FROM object_values WHERE %[1]s AND shared
    UNION
    (SELECT object_id FROM object_values WHERE %[1]s AND NOT shared LIMIT $2)
)
SELECT o.producer, o.kind, o.written, o.hosts
FROM found f JOIN objects o ON o.id = f.id
ORDER BY o.producer, o.kind, o.hosts DESC, o.written
LIMIT $2`

// search returns the objects that have a string value matching q, by
// producer and kind, those most hosts have first. The second result tells
// whether the limit cut the list.
func (s *store) search(ctx context.Context, q string, m match) ([]searchRow, bool, error) {
	rows, err := s.pool.Query(ctx, fmt.Sprintf(searchSQL, matchBy[m]), q, searchLimit+1)
	if err != nil {
		return nil, false, err
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (searchRow, error) {
		var r searchRow
		var written string
		if err := row.Scan(&r.Producer, &r.Kind, &written, &r.Hosts); err != nil {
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

// waitingSince is when the record that waits longest to be made
// searchable was stored; nil when none waits. What was stored before it
// is what a search answers from, and its counts are exact for that
// moment. Read before the search, not after: a batch that ends between
// the two then makes the answer newer than it says, not older.
func (s *store) waitingSince(ctx context.Context) (*time.Time, error) {
	var since time.Time
	err := s.pool.QueryRow(ctx, `SELECT since FROM waiting ORDER BY seq LIMIT 1`).Scan(&since)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	since = since.UTC()
	return &since, err
}

// getSearch answers the objects that have a value, with their hosts
// counted: GET /api/search?q=VALUE[&match=prefix]. A row's found is the URL of its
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
	since, err := s.waitingSince(r.Context())
	if err != nil {
		serverError(w, "searching", err)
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
		Hosts    int             `json:"hosts"`
		Found    string          `json:"found"`
	}
	out := struct {
		Rows         []row      `json:"rows"`
		Truncated    bool       `json:"truncated"`
		WaitingSince *time.Time `json:"waiting_since,omitempty"`
	}{Rows: []row{}, Truncated: truncated, WaitingSince: since}
	for _, f := range rows {
		out.Rows = append(out.Rows, row{f.Producer, f.Kind, json.RawMessage(f.Object.JSON()), f.Hosts, f.FoundURL()})
	}
	writeJSON(w, out)
}
