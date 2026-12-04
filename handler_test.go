package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// mustHandler serves a store in a schema of its own in the database at
// FACTS_INVENTORY_TEST_DATABASE, dropped when the test ends. Every answer
// is held to openapi.yaml.
func mustHandler(t *testing.T) (described, *store) {
	t.Helper()
	s := mustOpen(t, mustSchema(t))
	return described{t: t, h: newHandler(s), asked: map[string]bool{}}, s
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
	return config
}

func mustOpen(t *testing.T, config *pgxpool.Config) *store {
	t.Helper()
	s, err := openStore(context.Background(), config.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s
}

// mustWaitForLock returns once a transaction waits for a lock of the kind
// that query counts.
func mustWaitForLock(t *testing.T, s *store, query string) {
	t.Helper()
	for range 100 {
		var waiting int
		if err := s.pool.QueryRow(context.Background(), query).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no transaction came to wait for the lock")
}

func mustHosts(t *testing.T, s *store, asked hostsAsked) []hostSummary {
	t.Helper()
	hosts, err := s.hosts(context.Background(), asked)
	if err != nil {
		t.Fatal(err)
	}
	return hosts
}

func mustExec(t *testing.T, s *store, query string) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), query); err != nil {
		t.Fatal(err)
	}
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

func post(h http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/records", strings.NewReader(body))
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	return resp
}

func mustPost(t *testing.T, h http.Handler, body string) {
	t.Helper()
	if resp := post(h, body); resp.Code != http.StatusOK {
		t.Fatalf("response = %d %q, want 200", resp.Code, resp.Body.String())
	}
}
