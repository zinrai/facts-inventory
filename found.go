package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/jackc/pgx/v5"
)

// foundQuery names the hosts of a search row: the row's object. Not the
// value searched for: the hosts of an object are those that sent it,
// whatever led to it.
type foundQuery struct {
	Producer string
	Kind     string
	Object   node
}

// foundHost is a host that has what a row describes. Only what names it:
// the rest is in its records.
type foundHost struct {
	MachineID string `json:"machine_id"`
	Host      string `json:"host"`
}

// foundHosts are the hosts of an object. From the index of host_objects,
// which has the hosts of an object side by side; the table has them a
// page apart.
const foundHosts = `
SELECT s.machine_id, s.host
FROM objects o JOIN host_objects h ON h.object_id = o.id JOIN hosts s ON s.id = h.host_id
WHERE o.producer = $1 AND o.kind = $2 AND md5(o.obj::text) = md5($3::jsonb::text)
ORDER BY s.host, s.machine_id`

func (s *store) foundHosts(ctx context.Context, f foundQuery) ([]foundHost, error) {
	rows, err := s.pool.Query(ctx, foundHosts, f.Producer, f.Kind, f.Object.JSON())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (foundHost, error) {
		var h foundHost
		err := row.Scan(&h.MachineID, &h.Host)
		return h, err
	})
}

// FoundURL names the row's hosts: what a row is goes through the query
// string, so that the server keeps nothing between the two requests.
func (r searchRow) FoundURL() string {
	v := url.Values{}
	v.Set("producer", r.Producer)
	v.Set("kind", r.Kind)
	v.Set("object", r.Object.JSON())
	return "/api/found?" + v.Encode()
}

func parseFoundQuery(v url.Values) (foundQuery, error) {
	f := foundQuery{Producer: v.Get("producer"), Kind: v.Get("kind")}
	var err error
	f.Object, err = parseNode([]byte(v.Get("object")))
	if err != nil || !f.Object.IsObject() || f.Producer == "" || f.Kind == "" {
		return f, errors.New("producer, kind and object are required, as the found of a search row has them")
	}
	return f, nil
}

// getFound answers the hosts a search row describes, as its found URL
// names them, with the row itself: a client shows it without reading the
// URL it followed.
func getFound(w http.ResponseWriter, r *http.Request, s *store, scans scans) {
	f, err := parseFoundQuery(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// A scan whatever the row: how many hosts it has is not known before
	// they are read.
	const isScan = true
	if !scans.enter(isScan) {
		busy(w)
		return
	}
	defer scans.leave(isScan)
	hosts, err := s.foundHosts(r.Context(), f)
	if err != nil {
		serverError(w, "reading hosts", err)
		return
	}
	writeJSON(w, struct {
		Producer string          `json:"producer"`
		Kind     string          `json:"kind"`
		Object   json.RawMessage `json:"object"`
		Hosts    []foundHost     `json:"hosts"`
	}{f.Producer, f.Kind, json.RawMessage(f.Object.JSON()), orEmpty(hosts)})
}
