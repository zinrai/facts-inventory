package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
WHERE %s
ORDER BY %s
LIMIT $3`

// Hosts by name, by the matches the search compares values by; of any
// name when only a time is given.
const anyHost = `$1 = ''`

var hostsBy = map[match]string{
	matchIs:     `host = $1`,
	matchPrefix: `host >= $1 AND host < $1 || chr(1114111)`,
}

// hostsAsked is what a client asks of the hosts: with a name those whose
// name matches it, with before those whose oldest record was generated
// before it, with receivedBefore those that sent nothing since. A client
// gives at least one. receivedSince leaves of them those that sent
// since. With limit, only so many, the first in their order; 0 is all.
type hostsAsked struct {
	name           string
	match          match
	before         time.Time
	receivedBefore time.Time
	receivedSince  time.Time
	limit          int
}

// conditions are what the hosts asked for have in common. One for each
// thing a client may give, which holds for every host when it was not
// given: the parameters are then the same whatever was asked.
func (asked hostsAsked) conditions() string {
	c := []string{anyHost, `$2::timestamptz IS NULL`, `$4::timestamptz IS NULL`, `$5::timestamptz IS NULL`}
	if asked.name != "" {
		c[0] = hostsBy[asked.match]
	}
	if !asked.before.IsZero() {
		c[1] = `oldest_generated_at < $2`
	}
	if !asked.receivedBefore.IsZero() {
		c[2] = `last_received_at < $4`
	}
	if !asked.receivedSince.IsZero() {
		c[3] = `last_received_at >= $5`
	}
	return strings.Join(c, " AND ")
}

// order is the order the hosts come in: those asked for by a time from
// the worst on, the oldest record or the longest silence first, as they
// are asked for to be looked at; else by name. It comes with what was
// asked, not as a choice of the client's.
func (asked hostsAsked) order() string {
	switch {
	case !asked.before.IsZero():
		return `oldest_generated_at, host, machine_id`
	case !asked.receivedBefore.IsZero():
		return `last_received_at, host, machine_id`
	default:
		return `host, machine_id`
	}
}

// timeOrNone is a time as a parameter, NULL for one that was not given.
func timeOrNone(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: !t.IsZero()}
}

// byPart tells whether the hosts asked for are named by less than a
// whole name: by the start of it, or by a time alone.
func (asked hostsAsked) byPart() bool {
	return asked.name == "" || asked.match != matchIs
}

func (s *store) hosts(ctx context.Context, asked hostsAsked) ([]hostSummary, error) {
	// A limit that is NULL is none, to PostgreSQL.
	limit := pgtype.Int8{Int64: int64(asked.limit), Valid: asked.limit > 0}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(hostsSQL, asked.conditions(), asked.order()),
		asked.name, timeOrNone(asked.before), limit, timeOrNone(asked.receivedBefore), timeOrNone(asked.receivedSince))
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
	if asked.before, err = parseTime(q, "oldest_before"); err != nil {
		return asked, err
	}
	if asked.receivedBefore, err = parseTime(q, "received_before"); err != nil {
		return asked, err
	}
	if asked.receivedSince, err = parseTime(q, "received_since"); err != nil {
		return asked, err
	}
	if asked.name == "" && asked.before.IsZero() && asked.receivedBefore.IsZero() {
		// Every host is not given out: nothing is known that needs them
		// all, and what asks for them means some of them. Nor those that
		// sent since a time, which are nearly all.
		return asked, errors.New("host, oldest_before or received_before is required")
	}
	return asked, nil
}

// parseTime reads a time a client may give; the zero time for none.
func parseTime(q url.Values, name string) (time.Time, error) {
	if q.Get(name) == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, q.Get(name))
	if err != nil {
		return t, fmt.Errorf("%s is a time as in RFC 3339, such as 2026-12-01T00:00:00Z", name)
	}
	return t, nil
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
