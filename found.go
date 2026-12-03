package main

import (
	"context"
	"encoding/json"
	"errors"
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
	Prefix   bool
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
	byValue := valueIs
	if f.Prefix {
		byValue = valueStartsWith
	}
	rows, err := s.pool.Query(ctx, `
SELECT l.machine_id, l.host, l.generated_at, l.received_at, o.obj
FROM objects o JOIN host_objects h ON h.object_id = o.id
JOIN latest l ON l.machine_id = h.machine_id AND l.producer = h.producer AND l.kind = h.kind
WHERE o.id IN (`+byValue+`)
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

func (r searchRow) FoundURL() string {
	return foundQuery{r.Producer, r.Kind, r.Object, r.PerHost, r.q, r.prefix}.url("")
}

func (f foundQuery) url(format string) string {
	v := url.Values{}
	v.Set("producer", f.Producer)
	v.Set("kind", f.Kind)
	v.Set("object", f.Object.JSON())
	if len(f.PerHost) > 0 {
		v.Set("per_host", strings.Join(f.PerHost, ","))
	}
	v.Set("q", f.Q)
	if f.Prefix {
		v.Set("match", "prefix")
	}
	if format != "" {
		v.Set("format", format)
	}
	return "/found?" + v.Encode()
}

func parseFoundQuery(v url.Values) (foundQuery, error) {
	f := foundQuery{Producer: v.Get("producer"), Kind: v.Get("kind"), Q: v.Get("q"), Prefix: v.Get("match") == "prefix"}
	var err error
	f.Object, err = parseNode([]byte(v.Get("object")))
	if err != nil || !f.Object.IsObject() || f.Producer == "" || f.Kind == "" || f.Q == "" {
		return f, errors.New("producer, kind, object and q are required")
	}
	if v.Get("per_host") != "" {
		f.PerHost = strings.Split(v.Get("per_host"), ",")
	}
	return f, nil
}
