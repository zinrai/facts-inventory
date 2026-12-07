package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// mustHandler serves a store in a schema of its own in the database at
// FACTS_INVENTORY_TEST_DATABASE, dropped when the test ends. Every answer
// is held to openapi.yaml.
func mustHandler(t *testing.T) (described, *store) {
	t.Helper()
	h, s, _ := mustHandlerOfScans(t)
	return h, s
}

// mustHandlerOfScans is mustHandler with the scans it serves, for a test
// to take their places.
func mustHandlerOfScans(t *testing.T) (described, *store, scans) {
	t.Helper()
	s := mustOpen(t, mustSchema(t))
	scans, err := newScans(testMaxScans, 4)
	if err != nil {
		t.Fatal(err)
	}
	return described{t: t, h: newHandler(s, scans), s: s, asked: &sync.Map{}}, s, scans
}

// mustSchema makes a schema of the test's own and returns how to connect
// to it.
func mustSchema(t *testing.T) *pgxpool.Config {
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
	// The schema's name, to tell this test's connections from whatever
	// else uses the database.
	config.ConnConfig.RuntimeParams["application_name"] = schema
	return config
}

// testMaxScans is how many scans a test's handler serves at once.
const testMaxScans = 2

func mustOpen(t *testing.T, config *pgxpool.Config) *store {
	t.Helper()
	s, err := openStore(context.Background(), config.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s
}

// execer is a pool, a connection or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func mustExec(t *testing.T, db execer, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// mustBegin begins a transaction that is rolled back when the test ends,
// unless the test committed it.
func mustBegin(t *testing.T, s *store, options pgx.TxOptions) pgx.Tx {
	t.Helper()
	tx, err := s.pool.BeginTx(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	return tx
}

func mustCommit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func mustParse(t *testing.T, lines string) []record {
	t.Helper()
	records, err := parseRecords([]byte(lines))
	if err != nil {
		t.Fatal(err)
	}
	return records
}

// mustWaitForLock returns once a connection of this test waits for a
// lock.
func mustWaitForLock(t *testing.T, s *store) {
	t.Helper()
	for range 100 {
		var waiting int
		err := s.pool.QueryRow(context.Background(), `
SELECT count(*) FROM pg_stat_activity
WHERE application_name = current_setting('application_name') AND wait_event_type = 'Lock'`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no request came to wait for a lock")
}

func mustHosts(t *testing.T, s *store, asked hostsAsked) []hostSummary {
	t.Helper()
	hosts, err := s.hosts(context.Background(), asked)
	if err != nil {
		t.Fatal(err)
	}
	return hosts
}

// mustDelete deletes a host the way a client does, and returns once the
// search knows.
func mustDelete(t *testing.T, h described, machineID string) {
	t.Helper()
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest(http.MethodDelete, "/api/hosts/"+machineID, nil))
	if resp.Code != http.StatusNoContent {
		t.Fatalf("DELETE of %s = %d %q, want 204", machineID, resp.Code, resp.Body.String())
	}
	mustMakeSearchable(t, h.s)
}

// mustMakeSearchable makes every record that waits searchable, as
// makeSearchable does while facts-inventory runs: no test runs it beside
// itself, so that a test says when the search catches up.
func mustMakeSearchable(t *testing.T, s *store) {
	t.Helper()
	for {
		n, err := s.indexOnce(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

func latestLines(t *testing.T, s *store, machineID string) []string {
	t.Helper()
	return queryLines(t, s, `SELECT l.line FROM latest l JOIN hosts h ON h.id = l.host_id WHERE h.machine_id = $1 ORDER BY l.producer, l.kind`, machineID)
}

// countRows is how many rows a table of the search index has.
func countRows(t *testing.T, s *store, table string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func receivedAt(t *testing.T, s *store, machineID string) time.Time {
	t.Helper()
	var at time.Time
	err := s.pool.QueryRow(context.Background(),
		`SELECT l.received_at FROM latest l JOIN hosts h ON h.id = l.host_id WHERE h.machine_id = $1`, machineID).Scan(&at)
	if err != nil {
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

const (
	hostA = "0123456789abcdef0123456789abcdef"
	hostB = "fedcba9876543210fedcba9876543210"
)

func get(t *testing.T, h http.Handler, url string) string {
	t.Helper()
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %q, want 200", url, resp.Code, resp.Body.String())
	}
	return resp.Body.String()
}

func line(machineID, kind, generatedAt, data string) string {
	return fmt.Sprintf(`{"kind":%q,"kind_version":1,"host":"node01","machine_id":%q,"generated_at":%q,"producer":"hostfacts","producer_version":"0.1.0","data":%s}`+"\n",
		kind, machineID, generatedAt, data)
}

func mustDecode(t *testing.T, body string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatal(err)
	}
}

// lineOf is a line of a host by the number n.
func lineOf(n int, kind, data string) string {
	return fmt.Sprintf(`{"kind":%q,"kind_version":1,"host":"node%02d","machine_id":"%032x","generated_at":"2026-12-01T00:00:00Z","producer":"hostfacts","producer_version":"0.1.0","data":%s}`+"\n",
		kind, n, n, data)
}

func post(h http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/records", strings.NewReader(body))
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	return resp
}

// mustPost sends records the way a host does, and returns once they are
// searchable. post is for a test of the time between.
func mustPost(t *testing.T, h described, body string) {
	t.Helper()
	if resp := post(h, body); resp.Code != http.StatusOK {
		t.Fatalf("response = %d %q, want 200", resp.Code, resp.Body.String())
	}
	mustMakeSearchable(t, h.s)
}

const openssl301 = `{"packages":[{"name":"openssl","version":"3.0.1"}]}`
