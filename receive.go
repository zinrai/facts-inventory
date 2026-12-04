package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type addResult struct {
	stored, notNewer int
}

// add stores the records of one request in one transaction: a host is never
// stored half updated, and a request that fails stores nothing.
func (s *store) add(ctx context.Context, records []record) (addResult, error) {
	var res addResult
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		res, err = addRecords(ctx, tx, records)
		return err
	})
	return res, err
}

func addRecords(ctx context.Context, tx pgx.Tx, records []record) (addResult, error) {
	var res addResult
	ids := machineIDs(records)
	if err := lockHosts(ctx, tx, ids); err != nil {
		return res, err
	}
	for _, r := range records {
		replaced, err := addRecord(ctx, tx, r)
		if err != nil {
			return addResult{}, err
		}
		if replaced {
			res.stored++
		} else {
			res.notNewer++
		}
	}
	return res, summarizeHosts(ctx, tx, ids)
}

// upsertLatest replaces a record only with a newer one: a record whose
// generated_at is not after the stored one's is a resend or an older file.
// In the statement, not checked before it: two requests about a producer
// and kind never seen before find no row to compare with.
const upsertLatest = `
INSERT INTO latest AS l (machine_id, producer, kind, host, generated_at, received_at, line, data)
VALUES ($1, $2, $3, $4, $5, now(), $6, $7::jsonb)
ON CONFLICT (machine_id, producer, kind) DO UPDATE
SET host = EXCLUDED.host, generated_at = EXCLUDED.generated_at, received_at = EXCLUDED.received_at,
    line = EXCLUDED.line, data = EXCLUDED.data
WHERE l.generated_at < EXCLUDED.generated_at`

// noteArrival records that the stored record arrived again. A resend
// changes no record but is an arrival: a producer that broke leaves its old
// file to be sent every day, and only then does its record show as
// generated long ago but received now, not as a host that sends no more.
const noteArrival = `
UPDATE latest SET received_at = now()
WHERE machine_id = $1 AND producer = $2 AND kind = $3 AND generated_at = $4`

// addRecord reports whether the record was stored. The search index is
// rebuilt only when data changed: hosts resend unchanged facts every day.
func addRecord(ctx context.Context, tx pgx.Tx, r record) (bool, error) {
	// Microseconds, as PostgreSQL keeps them: a finer generated_at would
	// otherwise look newer than itself once stored.
	at := r.At.Truncate(time.Microsecond)
	var prevAt time.Time
	var sameData bool
	err := tx.QueryRow(ctx,
		`SELECT generated_at, data = $4::jsonb FROM latest WHERE machine_id = $1 AND producer = $2 AND kind = $3 FOR UPDATE`,
		r.MachineID, r.Producer, r.Kind, string(r.Data)).Scan(&prevAt, &sameData)
	known := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if known && !at.After(prevAt) {
		_, err := tx.Exec(ctx, noteArrival, r.MachineID, r.Producer, r.Kind, at)
		return false, err
	}
	tag, err := tx.Exec(ctx, upsertLatest, r.MachineID, r.Producer, r.Kind, r.Host, at, string(r.line), string(r.Data))
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if known && sameData {
		return true, nil
	}
	return true, indexRecord(ctx, tx, r)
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
