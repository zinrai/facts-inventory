package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// database is the PostgreSQL database every test makes a schema in.
var database = os.Getenv("FACTS_INVENTORY_TEST_DATABASE")

// TestMain stops before any test, not in each: without a database no test
// can run, and one message says so better than one per test. Not a skip: a
// run that tested nothing must not pass.
func TestMain(m *testing.M) {
	if database == "" {
		fmt.Fprintln(os.Stderr, "FACTS_INVENTORY_TEST_DATABASE must name a PostgreSQL database the tests may create schemas in; see Development in README.md")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestNewerRecordReplacesTheLatest(t *testing.T) {
	h, s := mustHandler(t)

	mustPost(t, h, line(hostA, "dmi", "2026-12-01T00:00:00Z", `{"serial":"S1"}`))
	mustPost(t, h, line(hostA, "dmi", "2026-12-02T00:00:00Z", `{"serial":"S2"}`))

	if got := latestLines(t, s, hostA); len(got) != 1 || !strings.Contains(got[0], "S2") {
		t.Errorf("latest = %q, want the record of 12-02 alone", got)
	}
}

func TestOlderRecordDoesNotReplaceNewer(t *testing.T) {
	h, s := mustHandler(t)

	mustPost(t, h, line(hostA, "dmi", "2026-12-02T00:00:00Z", `{"serial":"new"}`))
	mustPost(t, h, line(hostA, "dmi", "2026-12-01T00:00:00Z", `{"serial":"old"}`))

	if got := latestLines(t, s, hostA); len(got) != 1 || !strings.Contains(got[0], "new") {
		t.Errorf("latest = %q, want the newer record alone", got)
	}
}

func TestResentRecordIsNotedAsArrived(t *testing.T) {
	h, s := mustHandler(t)
	file := line(hostA, "dmi", "2026-12-01T00:00:00Z", `{}`)
	mustPost(t, h, file)
	first := receivedAt(t, s, hostA)

	mustPost(t, h, file)

	if again := receivedAt(t, s, hostA); !again.After(first) {
		t.Errorf("received_at = %v after the resend, want later than %v", again, first)
	}
}

// mustHandler serves a store in a schema of its own in the database at
// FACTS_INVENTORY_TEST_DATABASE, dropped when the test ends. Every answer
// is held to openapi.yaml.
func mustHandler(t *testing.T) (described, *store) {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	schema := "test_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn, err := pgx.Connect(ctx, database)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})

	config, err := pgxpool.ParseConfig(database)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	s, err := openStore(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return described{t: t, h: newHandler(s), asked: map[string]bool{}}, s
}

func latestLines(t *testing.T, s *store, machineID string) []string {
	t.Helper()
	return queryLines(t, s, "SELECT line FROM latest WHERE machine_id = $1 ORDER BY producer, kind", machineID)
}

func receivedAt(t *testing.T, s *store, machineID string) time.Time {
	t.Helper()
	var at time.Time
	if err := s.pool.QueryRow(context.Background(), "SELECT received_at FROM latest WHERE machine_id = $1", machineID).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func queryLines(t *testing.T, s *store, query string, args ...any) []string {
	t.Helper()
	rows, err := s.pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return lines
}
