package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type addResult struct {
	stored, notNewer int
}

// arrival is what became of a record that arrived.
type arrival int

const (
	// notNewer: a resend or an older record, and nothing was stored.
	notNewer arrival = iota
	// storedSame: stored, with the data the search is made of as it was.
	storedSame
	// storedChanged: stored, and its host waits to be made searchable.
	storedChanged
)

func (res *addResult) count(a arrival) {
	if a == notNewer {
		res.notNewer++
		return
	}
	res.stored++
}

// add stores the records of one request in one transaction: a host is never
// stored half updated, and a request that fails stores nothing. They are
// stored and no more: what a search finds is made of them afterwards, see
// makeSearchable, so that a request is answered as soon as its records
// are kept and waits for no other.
func (s *store) add(ctx context.Context, records []record) (addResult, error) {
	var res addResult
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		res, err = addRecords(ctx, tx, records)
		return err
	})
	return res, err
}

// addRecords stores the records that are newer than those kept, and notes
// the hosts whose data changed as waiting to be made searchable.
func addRecords(ctx context.Context, tx pgx.Tx, records []record) (addResult, error) {
	var res addResult
	hosts, err := lockHosts(ctx, tx, records)
	if err != nil {
		return res, err
	}
	kept, err := keptRecords(ctx, tx, hosts)
	if err != nil {
		return res, err
	}
	var changed []int64
	for _, r := range records {
		host := hosts[r.MachineID]
		a, err := addRecord(ctx, tx, host, r, kept)
		if err != nil {
			return addResult{}, err
		}
		res.count(a)
		if a == storedChanged {
			changed = append(changed, host)
		}
	}
	slices.Sort(changed)
	if _, err := tx.Exec(ctx, noteWaiting, slices.Compact(changed)); err != nil {
		return addResult{}, err
	}
	if _, err := tx.Exec(ctx, summarize, hosts.all()); err != nil {
		return addResult{}, err
	}
	return res, nil
}

type hostIDs map[string]int64

func (ids hostIDs) all() []int64 {
	all := make([]int64, 0, len(ids))
	for _, id := range ids {
		all = append(all, id)
	}
	return all
}

// firstRecords are the records by which the hosts of a request are first
// known, one per machine_id, in the order of machine_id: every request
// then locks hosts in one order, and two never wait for each other.
func firstRecords(records []record) []record {
	first := slices.Clone(records)
	slices.SortStableFunc(first, func(a, b record) int { return cmp.Compare(a.MachineID, b.MachineID) })
	return slices.CompactFunc(first, func(a, b record) bool { return a.MachineID == b.MachineID })
}

// insertHosts makes the rows of the hosts not known yet. What a row tells
// of its host is the record's own until summarize, in the same
// transaction, tells it from all the host's records.
const insertHosts = `
INSERT INTO hosts (machine_id, host, last_generated_at, last_received_at, records,
                   oldest_producer, oldest_kind, oldest_generated_at, oldest_received_at)
SELECT m, h, at, now(), 0, p, k, at, now()
FROM unnest($1::text[], $2::text[], $3::timestamptz[], $4::text[], $5::text[]) AS r(m, h, at, p, k)
ON CONFLICT (machine_id) DO NOTHING`

// lockHosts makes the requests about a host take turns, until the
// transaction ends, and returns the numbers of the hosts. Without it two
// requests that arrive together, as the files of two producers do, each
// summarize the host without the other's record. Again when a host is
// missing: it was deleted while this request waited for its row, and is
// a new host now.
func lockHosts(ctx context.Context, tx pgx.Tx, records []record) (hostIDs, error) {
	var machineIDs, names, producers, kinds []string
	var ats []time.Time
	for _, r := range firstRecords(records) {
		machineIDs, names = append(machineIDs, r.MachineID), append(names, r.Host)
		producers, kinds, ats = append(producers, r.Producer), append(kinds, r.Kind), append(ats, r.At)
	}
	for {
		if _, err := tx.Exec(ctx, insertHosts, machineIDs, names, ats, producers, kinds); err != nil {
			return nil, err
		}
		ids, err := lockedHosts(ctx, tx, machineIDs)
		if err != nil || len(ids) == len(machineIDs) {
			return ids, err
		}
	}
}

func lockedHosts(ctx context.Context, tx pgx.Tx, machineIDs []string) (hostIDs, error) {
	rows, err := tx.Query(ctx, `SELECT machine_id, id FROM hosts WHERE machine_id = ANY($1) ORDER BY machine_id FOR UPDATE`, machineIDs)
	if err != nil {
		return nil, err
	}
	ids := hostIDs{}
	var machineID string
	var id int64
	_, err = pgx.ForEachRow(rows, []any{&machineID, &id}, func() error {
		ids[machineID] = id
		return nil
	})
	return ids, err
}

// recordOf names a record among the latest: of a producer and kind, of a
// host.
type recordOf struct {
	host           int64
	producer, kind string
}

// keptRecord is what is kept of a record that tells whether one that
// arrives replaces it.
type keptRecord struct {
	at   time.Time
	hash []byte
}

// keptRecords are the records kept of the hosts, which are locked: no
// other request changes them before this one ends.
func keptRecords(ctx context.Context, tx pgx.Tx, hosts hostIDs) (map[recordOf]keptRecord, error) {
	rows, err := tx.Query(ctx, `SELECT host_id, producer, kind, generated_at, data_hash FROM latest WHERE host_id = ANY($1)`, hosts.all())
	if err != nil {
		return nil, err
	}
	kept := map[recordOf]keptRecord{}
	var of recordOf
	var k keptRecord
	_, err = pgx.ForEachRow(rows, []any{&of.host, &of.producer, &of.kind, &k.at, &k.hash}, func() error {
		kept[of] = k
		return nil
	})
	return kept, err
}

const storeLatest = `
INSERT INTO latest (host_id, producer, kind, host, generated_at, received_at, line, data_hash)
VALUES ($1, $2, $3, $4, $5, now(), $6, $7)
ON CONFLICT (host_id, producer, kind) DO UPDATE
SET host = EXCLUDED.host, generated_at = EXCLUDED.generated_at, received_at = EXCLUDED.received_at,
    line = EXCLUDED.line, data_hash = EXCLUDED.data_hash`

// noteArrival records that the stored record arrived again. A resend
// changes no record but is an arrival: a producer that broke leaves its old
// file to be sent every day, and only then does its record show as
// generated long ago but received now, not as a host that sends no more.
// Not for a record older than the one kept: that one did not arrive again.
const noteArrival = `
UPDATE latest SET received_at = now()
WHERE host_id = $1 AND producer = $2 AND kind = $3 AND generated_at = $4`

const noteWaiting = `INSERT INTO waiting (host_id, since) SELECT h, now() FROM unnest($1::bigint[]) AS t(h)`

// addRecord stores a record that is newer than the one kept: a record
// whose generated_at is not after it is a resend or an older file. Its host waits to be made searchable only
// when its data is another: hosts send unchanged facts every day.
// The hash is of the data as sent: a producer that only respaces its
// output makes its records wait once, and nothing is found to change.
// A statement a record, not one a request of arrays: 8 to 10% slower for
// records that did not change, as measured, and read at a glance.
func addRecord(ctx context.Context, tx pgx.Tx, host int64, r record, kept map[recordOf]keptRecord) (arrival, error) {
	// Microseconds, as PostgreSQL keeps them: a finer generated_at would
	// otherwise look newer than itself once stored.
	at := r.At.Truncate(time.Microsecond)
	k, known := kept[recordOf{host, r.Producer, r.Kind}]
	if known && !at.After(k.at) {
		_, err := tx.Exec(ctx, noteArrival, host, r.Producer, r.Kind, at)
		return notNewer, err
	}
	hash := sha256.Sum256(r.Data)
	if _, err := tx.Exec(ctx, storeLatest, host, r.Producer, r.Kind, r.Host, at, string(r.line), hash[:]); err != nil {
		return notNewer, err
	}
	if known && bytes.Equal(k.hash, hash[:]) {
		return storedSame, nil
	}
	return storedChanged, nil
}

// maxBody bounds a POST. hostfacts-dpkg writes about 100 KB; a body far
// larger is not a record file.
const maxBody = 32 << 20

func postRecords(w http.ResponseWriter, r *http.Request, s *store) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		refuse(w, r, http.StatusRequestEntityTooLarge, err)
		return
	}
	records, err := parseRecords(body)
	if err != nil {
		refuse(w, r, http.StatusUnprocessableEntity, err)
		return
	}
	res, err := s.add(r.Context(), records)
	if err != nil {
		log.Printf("%s: storing records: %v", r.RemoteAddr, err)
		http.Error(w, "records could not be stored", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "stored %d, not newer %d\n", res.stored, res.notNewer)
}

func refuse(w http.ResponseWriter, r *http.Request, status int, err error) {
	log.Printf("%s: %d: %v", r.RemoteAddr, status, err)
	http.Error(w, err.Error(), status)
}
