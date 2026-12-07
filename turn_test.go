package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A newer record of a host is stored between the moment a batch reads the
// database as of and its end.
func TestRecordStoredWhileItsHostIsMadeSearchableIsFoundAfterTheNextBatch(t *testing.T) {
	h, s := mustHandler(t)
	post(h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", openssl301))
	batch := mustBegin(t, s, asOfOneMoment)
	// The moment the batch reads as of is that of its first statement.
	mustExec(t, batch, "SELECT 1")

	post(h, line(hostA, "dpkg", "2026-12-02T00:00:00Z", `{"packages":[{"name":"openssl","version":"3.0.2"}]}`))
	mustIndexBatch(t, batch)
	mustCommit(t, batch)

	if rows := mustSearch(t, s, "openssl", matchIs); len(rows) != 1 || rows[0].Object.Get("version").Text() != "3.0.1" {
		t.Errorf("rows after the batch = %+v, want 3.0.1, which it read", rows)
	}
	if since := waitingSince(t, h, "/api/search?q=openssl"); since == nil {
		t.Error("waiting_since is left out, want it told: the record of 12-02 still waits")
	}
	mustMakeSearchable(t, s)
	if rows := mustSearch(t, s, "openssl", matchIs); len(rows) != 1 || rows[0].Hosts != 1 || rows[0].Object.Get("version").Text() != "3.0.2" {
		t.Errorf("rows after the next = %+v, want 3.0.2 alone", rows)
	}
}

// Two facts-inventory run on one database, as two replicas do, while
// hosts gain and lose an object.
func TestTwoThatMakeRecordsSearchableAtOnceLeaveTheCountsRight(t *testing.T) {
	config := mustSchema(t)
	s, other := mustOpen(t, config), mustOpen(t, config)
	scans, err := newScans(testMaxScans, 4)
	if err != nil {
		t.Fatal(err)
	}
	h := described{t: t, h: newHandler(s, scans), s: s, asked: &sync.Map{}}
	const hosts, rounds = 8, 20
	ctx, sent := context.WithCancel(context.Background())
	failed := make(chan string, 2*hosts*rounds)
	var turns, senders sync.WaitGroup
	for _, each := range []*store{s, other} {
		turns.Go(func() { mustKeepMakingSearchable(ctx, each, failed) })
	}
	for n := range hosts {
		senders.Go(func() { gainAndLose(h, n, rounds, failed) })
	}
	senders.Wait()
	sent()
	turns.Wait()
	close(failed)
	for n := range hosts {
		mustPost(t, h, lineAt(n, openssl301, rounds))
	}

	for f := range failed {
		t.Error(f)
	}
	if rows := mustSearch(t, s, "openssl", matchIs); len(rows) != 1 || rows[0].Hosts != hosts {
		t.Errorf("rows = %+v, want openssl once with all %d hosts, which all have it in the end", rows, hosts)
	}
	if objects, links := countRows(t, s, "objects"), countRows(t, s, "host_objects"); objects != 1 || links != hosts {
		t.Errorf("objects = %d, links = %d; want 1 and %d", objects, links, hosts)
	}
}

// mustKeepMakingSearchable takes turn after turn until ctx is done, and
// tells of each that failed.
func mustKeepMakingSearchable(ctx context.Context, s *store, failed chan<- string) {
	for ctx.Err() == nil {
		if _, err := s.indexOnce(context.Background()); err != nil {
			failed <- "making searchable: " + err.Error()
		}
	}
}

// gainAndLose sends records of the host by the number n that have the
// object and lack it in turn. Half of the hosts gain it while the other
// half lose it, so that the last to lose it has it deleted as another
// has it stored.
func gainAndLose(h http.Handler, n, rounds int, failed chan<- string) {
	for round := range rounds {
		data := []string{openssl301, `{"packages":[]}`}[(round+n)%2]
		if resp := post(h, lineAt(n, data, round)); resp.Code != http.StatusOK {
			failed <- fmt.Sprintf("host %d round %d: %d %s", n+1, round, resp.Code, resp.Body.String())
		}
	}
}

// lineAt is the dpkg line of the host by the number n, generated at the
// minute.
func lineAt(n int, data string, minute int) string {
	return strings.Replace(lineOf(n+1, "dpkg", data), "2026-12-01T00:00:00Z", fmt.Sprintf("2026-12-01T00:%02d:00Z", minute), 1)
}

func mustIndexBatch(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := indexBatch(context.Background(), tx); err != nil {
		t.Fatal(err)
	}
}
