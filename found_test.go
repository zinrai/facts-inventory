package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestRowFoundByOwnValuesListsOnlyTheHostsWhoseValueMatched(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 6 {
		address := fmt.Sprintf(`{"addresses":[{"interface":"bond0.100","address":"10.%d.0.%d","prefix_length":24}]}`, 2+i%2, i)
		mustPost(t, h, lineOf(i+1, "net", `["address"]`, address))
	}

	rows := mustSearch(t, s, "10.3.", matchPrefix)

	if len(rows) != 1 || rows[0].Hosts != 3 {
		t.Fatalf("rows = %+v, want one row of the 3 hosts in 10.3.", rows)
	}
	hosts := mustFound(t, h, rows[0])
	if len(hosts) != 3 {
		t.Errorf("hosts = %+v, want the 3 hosts in 10.3.", hosts)
	}
	if names := []string{hosts[0].Host, hosts[1].Host, hosts[2].Host}; !slices.Equal(names, []string{"node02", "node04", "node06"}) {
		t.Errorf("hosts = %v, want node02, node04 and node06, whose addresses start with 10.3.", names)
	}
}

// mustFound follows a search row to its hosts the way a client does, by its
// URL: what a row is goes through the query string.
func mustFound(t *testing.T, h http.Handler, row searchRow) []foundHost {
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
