package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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

// hostsSQL reads what hosts tells of each host. Times are given, not a
// verdict on them: a host that sends no more is old in what it last sent,
// a broken producer whose old file is still sent only in its oldest
// record, and why is for a person to find out.
const hostsSQL = `
SELECT machine_id, host, last_generated_at, last_received_at, records,
       oldest_producer, oldest_kind, oldest_generated_at, oldest_received_at
FROM hosts
WHERE %s AND %s
ORDER BY %s
LIMIT $3`

// Hosts by name, by the matches the search compares values by; of any
// name when only a time is given.
const anyHost = `$1 = ''`

var hostsBy = map[match]string{
	matchIs:     `host = $1`,
	matchPrefix: `host >= $1 AND host < $1 || chr(1114111)`,
}

// Hosts by when their oldest record was generated: of any age, by name,
// or those with a record generated before a time, the oldest first. Those
// are asked for to be looked at from the worst on, so the order comes
// with them, not as a choice of the client's.
type hostsAged struct {
	where, order string
}

var (
	ofAnyAge    = hostsAged{`$2::timestamptz IS NULL`, `host, machine_id`}
	hostsBehind = hostsAged{`oldest_generated_at < $2`, `oldest_generated_at, host, machine_id`}
)

// hostsAsked is what a client asks of the hosts: with a name those whose
// name matches it, with a time those whose oldest record was generated
// before it. A client gives at least one. With limit, only so many of
// them, the first in their order; 0 is all of them.
type hostsAsked struct {
	name   string
	match  match
	before time.Time
	limit  int
}

// byPart tells whether the hosts asked for are named by less than a
// whole name: by the start of it, or by a time alone.
func (asked hostsAsked) byPart() bool {
	return asked.name == "" || asked.match != matchIs
}

func (s *store) hosts(ctx context.Context, asked hostsAsked) ([]hostSummary, error) {
	byName := anyHost
	if asked.name != "" {
		byName = hostsBy[asked.match]
	}
	aged, before := ofAnyAge, pgtype.Timestamptz{}
	if !asked.before.IsZero() {
		aged, before = hostsBehind, pgtype.Timestamptz{Time: asked.before, Valid: true}
	}
	// A limit that is NULL is none, to PostgreSQL.
	limit := pgtype.Int8{Int64: int64(asked.limit), Valid: asked.limit > 0}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(hostsSQL, byName, aged.where, aged.order), asked.name, before, limit)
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
SELECT l.producer, l.kind, l.generated_at, l.received_at, s.host
FROM hosts s JOIN latest l ON l.host_id = s.id
WHERE s.machine_id = $1 ORDER BY l.producer, l.kind`, machineID)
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

// removeHost deletes a host with everything kept of it. Here, not by SQL
// typed against the tables: the count of every object it had goes down
// with it, in the transaction that deletes it.
func (s *store) removeHost(ctx context.Context, machineID string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `SELECT id FROM hosts WHERE machine_id = $1 FOR UPDATE`, machineID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoHost
		}
		if err != nil {
			return err
		}
		had, err := queryIDs(ctx, tx, `SELECT object_id FROM host_objects WHERE host_id = $1`, id)
		if err != nil {
			return err
		}
		// Every one is there to lock: the host has them.
		if _, err := lockObjects(ctx, tx, had); err != nil {
			return err
		}
		var moved counts
		moved.add(had, -1)
		unused, err := countHosts(ctx, tx, moved)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM hosts WHERE id = $1`, id); err != nil {
			return err
		}
		return deleteObjects(ctx, tx, unused)
	})
}

// getHosts answers the hosts:
// GET /api/hosts?host=NAME[&match=prefix] or ?oldest_before=TIME, each
// with [&limit=N].
func getHosts(w http.ResponseWriter, r *http.Request, s *store, scans scans) {
	asked, err := parseHostsAsked(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	isScan := asked.byPart()
	if !scans.enter(isScan) {
		busy(w)
		return
	}
	defer scans.leave(isScan)
	hosts, err := s.hosts(r.Context(), asked)
	if err != nil {
		serverError(w, "listing hosts", err)
		return
	}
	writeJSON(w, hosts)
}

func parseHostsAsked(q url.Values) (hostsAsked, error) {
	asked := hostsAsked{name: q.Get("host")}
	var err error
	if asked.match, err = parseMatch(q.Get("match")); err != nil {
		return asked, err
	}
	if err := checkPart(asked.name, asked.match); asked.name != "" && err != nil {
		return asked, err
	}
	if asked.limit, err = parseLimit(q.Get("limit")); err != nil {
		return asked, err
	}
	if asked.name == "" && q.Get("oldest_before") == "" {
		// Every host is not given out: nothing is known that needs them
		// all, and what asks for them means some of them.
		return asked, errors.New("host or oldest_before is required")
	}
	if q.Get("oldest_before") == "" {
		return asked, nil
	}
	if asked.before, err = time.Parse(time.RFC3339, q.Get("oldest_before")); err != nil {
		return asked, errors.New("oldest_before is a time as in RFC 3339, such as 2026-12-01T00:00:00Z")
	}
	return asked, nil
}

// getHost answers when each record of a host was generated and received:
// GET /api/hosts/MACHINE_ID. The records themselves are
// /api/records?machine_id=MACHINE_ID, which cannot carry when they arrived.
func getHost(w http.ResponseWriter, r *http.Request, s *store) {
	machineID := r.PathValue("machine_id")
	h, err := s.host(r.Context(), machineID)
	if errors.Is(err, errNoHost) {
		http.Error(w, "no record of the host is kept", http.StatusNotFound)
		return
	}
	if err != nil {
		serverError(w, "reading host "+machineID, err)
		return
	}
	writeJSON(w, h)
}

// deleteHost deletes a host that is gone: DELETE /api/hosts/MACHINE_ID.
// A host that still sends is there again with its next records.
func deleteHost(w http.ResponseWriter, r *http.Request, s *store) {
	machineID := r.PathValue("machine_id")
	err := s.removeHost(r.Context(), machineID)
	if errors.Is(err, errNoHost) {
		http.Error(w, "no record of the host is kept", http.StatusNotFound)
		return
	}
	if err != nil {
		serverError(w, "deleting host "+machineID, err)
		return
	}
	log.Printf("%s: deleted host %s", r.RemoteAddr, machineID)
	w.WriteHeader(http.StatusNoContent)
}

// parseLimit reads how many hosts a client wants at most; none given is
// all of them. Not a limit of its own for a client that gives none: what
// hands the hosts to another tool needs them all.
func parseLimit(given string) (int, error) {
	if given == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(given)
	if err != nil || n < 1 {
		return 0, errors.New("limit is how many hosts to answer at most, 1 or more")
	}
	return n, nil
}
