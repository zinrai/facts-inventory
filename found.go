package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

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

// foundHosts are the hosts of an object. From the key of host_objects,
// which has the hosts of an object side by side; the table has them a
// page apart. A host that was deleted and is not yet taken out of the
// search has no row in hosts, and is not answered.
const foundHosts = `
SELECT s.machine_id, s.host
FROM objects o JOIN host_objects h ON h.object_id = o.id JOIN hosts s ON s.id = h.host_id
WHERE o.key = $1
ORDER BY s.host, s.machine_id`

func (f foundQuery) key() []byte {
	key := keyOf(f.Producer, f.Kind, f.Object)
	return key[:]
}

// fewHosts is how many hosts a row may have and be answered as a request
// by a key is: as many as the rows of a search. Reading them is as
// little, and the row of one host, which a serial or an address leads
// to, must not wait for the rows of every host.
const fewHosts = 500

// hostsOf is how many hosts have an object, as it is kept with it: 0 for
// one that is not kept.
func (s *store) hostsOf(ctx context.Context, f foundQuery) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT hosts FROM objects WHERE key = $1`, f.key()).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

func (s *store) foundHosts(ctx context.Context, f foundQuery) ([]foundHost, error) {
	rows, err := s.pool.Query(ctx, foundHosts, f.key())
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
	since, err := s.waitingSince(r.Context())
	if err != nil {
		serverError(w, "reading hosts", err)
		return
	}
	n, err := s.hostsOf(r.Context(), f)
	if err != nil {
		serverError(w, "reading hosts", err)
		return
	}
	// By the count as it is now, which may be another when the hosts are
	// read: it only tells a scan from none, and the hosts read are those
	// there are.
	isScan := n > fewHosts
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
		Producer     string          `json:"producer"`
		Kind         string          `json:"kind"`
		Object       json.RawMessage `json:"object"`
		Hosts        []foundHost     `json:"hosts"`
		WaitingSince *time.Time      `json:"waiting_since,omitempty"`
	}{f.Producer, f.Kind, json.RawMessage(f.Object.JSON()), orEmpty(hosts), since})
}
