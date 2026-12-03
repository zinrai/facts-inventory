package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFoldedRowListsOnlyTheHostsThatMatched(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 2 * (foldOver + 1) {
		address := fmt.Sprintf(`{"addresses":[{"interface":"bond0.100","address":"10.%d.0.%d","prefix_length":24}]}`, 2+i%2, i)
		mustPost(t, h, line(fmt.Sprintf("%032x", i+1), "net", "2026-12-01T00:00:00Z", address))
	}

	rows := mustSearch(t, s, "10.3.", matchPrefix)

	if len(rows) != 1 || rows[0].Hosts != foldOver+1 {
		t.Fatalf("rows = %+v, want one row of the %d hosts in 10.3.", rows, foldOver+1)
	}
	for _, host := range getFound(t, h, rows[0]) {
		if !strings.HasPrefix(host.Own["address"], "10.3.") {
			t.Errorf("host %s with %s listed for 10.3.", host.MachineID, host.Own["address"])
		}
	}
}

// getFound follows a search row to its hosts the way a client does, by its
// URL: what a row is goes through the query string.
func getFound(t *testing.T, h http.Handler, row searchRow) []foundHost {
	t.Helper()
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, row.FoundURL(), nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("found = %d %q", resp.Code, resp.Body.String())
	}
	var found struct {
		Hosts []foundHost `json:"hosts"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &found); err != nil {
		t.Fatal(err)
	}
	return found.Hosts
}
