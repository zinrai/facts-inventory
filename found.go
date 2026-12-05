package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
)

// foundQuery names the hosts of a search row: the row's object and
// per-host properties, and the value searched for. The value too, not the
// row alone: for "10.3." the row is any /24 address on bond0.100, and
// without it every host with such an address would be listed.
type foundQuery struct {
	Producer string
	Kind     string
	Object   node
	PerHost  []string
	Q        string
	Match    match
}

// foundHost is a host that has what a row describes, with its own values
// of the row's per-host properties.
type foundHost struct {
	MachineID string            `json:"machine_id"`
	Host      string            `json:"host"`
	Own       map[string]string `json:"own,omitempty"`
}

// foundObject finds the row's object, and tells whether a value of the
// object itself matched: then every host that has it is the row's.
const foundObject = `
SELECT o.id, EXISTS (SELECT 1 FROM object_values WHERE object_id = o.id AND %s)
FROM objects o
WHERE o.producer = $2 AND o.kind = $3 AND md5(o.obj::text) = md5($4::jsonb::text) AND o.per_host = $5`

// foundHosts are the hosts of an object: all of them, or those with an
// own value that matched. From the index of host_objects, which has the
// hosts of an object side by side with their own values; the table has
// them a page apart.
const foundHosts = `
SELECT s.machine_id, s.host, h.own
FROM host_objects h JOIN hosts s ON s.id = h.host_id
WHERE h.object_id = $2
  AND ($3 OR h.host_id IN (SELECT host_id FROM own_values WHERE object_id = $2 AND %s))
ORDER BY s.host, s.machine_id`

func (s *store) foundHosts(ctx context.Context, f foundQuery) ([]foundHost, error) {
	var object int64
	var whole bool
	err := s.pool.QueryRow(ctx, fmt.Sprintf(foundObject, matchBy[f.Match]),
		f.Q, f.Producer, f.Kind, f.Object.JSON(), orEmpty(f.PerHost)).Scan(&object, &whole)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(foundHosts, matchBy[f.Match]), f.Q, object, whole)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (foundHost, error) {
		var h foundHost
		var own []map[string]any
		err := row.Scan(&h.MachineID, &h.Host, &own)
		h.Own = ownValues(own, f.PerHost)
		return h, err
	})
}

// ownValues are a host's values of the per-host properties. A host with
// several such objects, as two disks of one model, has them side by side.
func ownValues(own []map[string]any, keys []string) map[string]string {
	if len(keys) == 0 {
		return nil
	}
	values := map[string]string{}
	for _, k := range keys {
		values[k] = strings.Join(valuesOf(own, k), ", ")
	}
	return values
}

func valuesOf(own []map[string]any, key string) []string {
	var values []string
	for _, o := range own {
		values = append(values, ownText(o[key])...)
	}
	return values
}

// ownText is a value as text, or nothing for a property the object had
// not.
func ownText(v any) []string {
	switch v := v.(type) {
	case nil:
		return nil
	case string:
		return []string{v}
	default:
		b, _ := json.Marshal(v)
		return []string{string(b)}
	}
}

// FoundURL names the row's hosts: what a row is goes through the query
// string, so that the server keeps nothing between the two requests.
func (r searchRow) FoundURL() string {
	v := url.Values{}
	v.Set("producer", r.Producer)
	v.Set("kind", r.Kind)
	v.Set("object", r.Object.JSON())
	// As JSON, not joined by commas: a name may hold one.
	names, _ := json.Marshal(orEmpty(r.PerHost))
	v.Set("per_host", string(names))
	v.Set("q", r.q)
	v.Set("match", string(r.match))
	return "/api/found?" + v.Encode()
}

func parseFoundQuery(v url.Values) (foundQuery, error) {
	f := foundQuery{Producer: v.Get("producer"), Kind: v.Get("kind"), Q: v.Get("q")}
	var err error
	f.Match, err = parseMatch(v.Get("match"))
	if err != nil {
		return f, err
	}
	if err := checkPart(f.Q, f.Match); err != nil {
		return f, err
	}
	f.Object, err = parseNode([]byte(v.Get("object")))
	if err != nil || !f.Object.IsObject() || f.Producer == "" || f.Kind == "" || f.Q == "" {
		return f, errors.New("producer, kind, object and q are required")
	}
	if err := json.Unmarshal([]byte(v.Get("per_host")), &f.PerHost); err != nil {
		return f, errors.New("per_host is a list of names")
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
		PerHost  []string        `json:"per_host"`
		Q        string          `json:"q"`
		Match    string          `json:"match"`
		Hosts    []foundHost     `json:"hosts"`
	}{f.Producer, f.Kind, json.RawMessage(f.Object.JSON()), orEmpty(f.PerHost), f.Q, string(f.Match), orEmpty(hosts)})
}
