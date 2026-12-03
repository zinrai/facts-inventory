package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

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

// foundHost is a host that has what a row describes, with the times a
// person judges it by and its own values of the row's per-host properties.
type foundHost struct {
	MachineID   string            `json:"machine_id"`
	Host        string            `json:"host"`
	GeneratedAt time.Time         `json:"generated_at"`
	ReceivedAt  time.Time         `json:"received_at"`
	Own         map[string]string `json:"own,omitempty"`
}

// foundHosts returns the hosts that have what a search row describes: an
// object of the producer and kind that, without the per-host properties,
// equals object. coalesce, as a row without per-host properties passes a
// nil list, which reaches PostgreSQL as NULL, and obj - NULL matches
// nothing.
func (s *store) foundHosts(ctx context.Context, f foundQuery) ([]foundHost, error) {
	rows, err := s.pool.Query(ctx, `
SELECT l.machine_id, l.host, l.generated_at, l.received_at, o.obj
FROM objects o JOIN host_objects h ON h.object_id = o.id
JOIN latest l ON l.machine_id = h.machine_id AND l.producer = h.producer AND l.kind = h.kind
WHERE o.id IN (`+valuesBy[f.Match]+`)
  AND o.producer = $2 AND o.kind = $3 AND o.obj - coalesce($4::text[], '{}') = $5::jsonb
ORDER BY l.host, l.machine_id`, f.Q, f.Producer, f.Kind, f.PerHost, f.Object.JSON())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (foundHost, error) {
		var h foundHost
		var obj map[string]any
		if err := row.Scan(&h.MachineID, &h.Host, &h.GeneratedAt, &h.ReceivedAt, &obj); err != nil {
			return h, err
		}
		h.GeneratedAt, h.ReceivedAt = h.GeneratedAt.UTC(), h.ReceivedAt.UTC()
		h.Own = ownValues(obj, f.PerHost)
		return h, nil
	})
}

func ownValues(obj map[string]any, keys []string) map[string]string {
	if len(keys) == 0 {
		return nil
	}
	own := map[string]string{}
	for _, k := range keys {
		switch v := obj[k].(type) {
		case string:
			own[k] = v
		case nil:
		default:
			b, _ := json.Marshal(v)
			own[k] = string(b)
		}
	}
	return own
}

// FoundURL names the row's hosts: what a row is goes through the query
// string, so that the server keeps nothing between the two requests.
func (r searchRow) FoundURL() string {
	v := url.Values{}
	v.Set("producer", r.Producer)
	v.Set("kind", r.Kind)
	v.Set("object", r.Object.JSON())
	if len(r.PerHost) > 0 {
		v.Set("per_host", strings.Join(r.PerHost, ","))
	}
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
	if v.Get("per_host") != "" {
		f.PerHost = strings.Split(v.Get("per_host"), ",")
	}
	return f, nil
}

// foundAPI answers the hosts a search row describes, as its found URL
// names them, with the row itself: a client shows it without reading the
// URL it followed.
func foundAPI(w http.ResponseWriter, r *http.Request, s *store) {
	f, err := parseFoundQuery(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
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
