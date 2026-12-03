package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type hostSummary struct {
	MachineID       string     `json:"machine_id"`
	Host            string     `json:"host"`
	LastGeneratedAt time.Time  `json:"last_generated_at"`
	LastReceivedAt  time.Time  `json:"last_received_at"`
	Records         int        `json:"records"`
	OldestRecord    recordTime `json:"oldest_record"`
}

var errNoHost = errors.New("no such host")

// hostsSQL summarizes the hosts. A host's name is the one in its newest
// record. Times are given, not a verdict on them: a host that sends no
// more is old in what it last sent, a broken producer whose old file is
// still sent only in its oldest record, and why is for a person to find
// out.
const hostsSQL = `
SELECT machine_id, host, last_generated_at, last_received_at, records,
       oldest_producer, oldest_kind, oldest_generated_at, oldest_received_at FROM (
    SELECT machine_id, (array_agg(host ORDER BY generated_at DESC))[1] AS host,
           max(generated_at) AS last_generated_at, max(received_at) AS last_received_at, count(*) AS records,
           (array_agg(producer ORDER BY generated_at, producer, kind))[1] AS oldest_producer,
           (array_agg(kind ORDER BY generated_at, producer, kind))[1] AS oldest_kind,
           min(generated_at) AS oldest_generated_at,
           (array_agg(received_at ORDER BY generated_at, producer, kind))[1] AS oldest_received_at
    FROM latest GROUP BY machine_id
) h WHERE %s ORDER BY %s`

// Hosts by name, compared as the search compares values.
const anyHost = `$1 = ''`

var hostsBy = map[match]string{
	matchIs:       `host COLLATE "C" = $1`,
	matchPrefix:   `host COLLATE "C" >= $1 AND host COLLATE "C" < $1 || chr(1114111)`,
	matchContains: `host COLLATE "C" LIKE ` + likeContaining,
}

// hostOrders are the orders the hosts can be asked in, by the name a
// client gives. An order is a question, not a column to sort by: oldest
// asks which hosts have a record that is no longer generated.
var hostOrders = map[string]string{
	"host":   `host, machine_id`,
	"oldest": `oldest_generated_at, host, machine_id`,
}

// hosts returns every host, or with a name those whose name matches it,
// in one of hostOrders.
func (s *store) hosts(ctx context.Context, name string, m match, order string) ([]hostSummary, error) {
	byName := anyHost
	if name != "" {
		byName = hostsBy[m]
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(hostsSQL, byName, hostOrders[order]), name)
	if err != nil {
		return nil, err
	}
	hosts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (hostSummary, error) {
		var h hostSummary
		o := &h.OldestRecord
		err := row.Scan(&h.MachineID, &h.Host, &h.LastGeneratedAt, &h.LastReceivedAt, &h.Records,
			&o.Producer, &o.Kind, &o.GeneratedAt, &o.ReceivedAt)
		// UTC, not the zone of the session: the records' times are in UTC.
		h.LastGeneratedAt, h.LastReceivedAt = h.LastGeneratedAt.UTC(), h.LastReceivedAt.UTC()
		o.GeneratedAt, o.ReceivedAt = o.GeneratedAt.UTC(), o.ReceivedAt.UTC()
		return h, err
	})
	return orEmpty(hosts), err
}

// hostDetail is a host with when each of its records was generated and
// received: a record as the host sent it cannot tell when it arrived.
type hostDetail struct {
	MachineID string       `json:"machine_id"`
	Host      string       `json:"host"`
	Records   []recordTime `json:"records"`
}

type recordTime struct {
	Producer    string    `json:"producer"`
	Kind        string    `json:"kind"`
	GeneratedAt time.Time `json:"generated_at"`
	ReceivedAt  time.Time `json:"received_at"`
}

func (s *store) host(ctx context.Context, machineID string) (hostDetail, error) {
	h := hostDetail{MachineID: machineID}
	rows, err := s.pool.Query(ctx, `
SELECT producer, kind, generated_at, received_at, first_value(host) OVER (ORDER BY generated_at DESC)
FROM latest WHERE machine_id = $1 ORDER BY producer, kind`, machineID)
	if err != nil {
		return h, err
	}
	h.Records, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordTime, error) {
		var t recordTime
		err := row.Scan(&t.Producer, &t.Kind, &t.GeneratedAt, &t.ReceivedAt, &h.Host)
		t.GeneratedAt, t.ReceivedAt = t.GeneratedAt.UTC(), t.ReceivedAt.UTC()
		return t, err
	})
	if err == nil && len(h.Records) == 0 {
		return h, errNoHost
	}
	return h, err
}

// getHosts answers the hosts:
// GET /api/hosts[?host=NAME[&match=prefix|contains]][&order=host|oldest].
func getHosts(w http.ResponseWriter, r *http.Request, s *store) {
	order := r.URL.Query().Get("order")
	if order == "" {
		order = "host"
	}
	if hostOrders[order] == "" {
		http.Error(w, "order is host or oldest", http.StatusBadRequest)
		return
	}
	m, err := parseMatch(r.URL.Query().Get("match"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hosts, err := s.hosts(r.Context(), r.URL.Query().Get("host"), m, order)
	if err != nil {
		serverError(w, "listing hosts", err)
		return
	}
	writeJSON(w, hosts)
}

// getHost answers when each record of a host was generated and received:
// GET /api/hosts/MACHINE_ID. The records themselves are
// /api/records?machine_id=MACHINE_ID, which cannot carry when they arrived.
func getHost(w http.ResponseWriter, r *http.Request, s *store) {
	machineID := r.PathValue("machine_id")
	h, err := s.host(r.Context(), machineID)
	if errors.Is(err, errNoHost) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, "reading host "+machineID, err)
		return
	}
	writeJSON(w, h)
}
