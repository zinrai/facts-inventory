package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAnOrderThatIsNotKnownIsRefused(t *testing.T) {
	h, _ := mustHandler(t)

	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/hosts?order=size", nil))

	if resp.Code != http.StatusBadRequest {
		t.Errorf("GET /api/hosts?order=size = %d, want 400: an order is not a column to sort by", resp.Code)
	}
}

func TestHostsAreFoundByName(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`))

	for _, tc := range []struct {
		name string
		m    match
		want int
	}{{"node01", matchIs, 1}, {"node", matchIs, 0}, {"node", matchPrefix, 1}, {"ode", matchPrefix, 0}, {"ode", matchContains, 1}, {"", matchIs, 1}} {
		hosts, err := s.hosts(context.Background(), tc.name, tc.m, "host")
		if err != nil {
			t.Fatal(err)
		}
		if len(hosts) != tc.want {
			t.Errorf("hosts whose name %s %q = %+v, want %d of node01", tc.m, tc.name, hosts, tc.want)
		}
	}
}

func TestHostsWithARecordNoLongerGeneratedComeFirst(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-02T00:00:00Z", `{}`))
	mustPost(t, h, line(hostB, "os", "2026-12-02T00:00:00Z", `{}`))
	mustPost(t, h, line(hostB, "dpkg", "2026-11-01T00:00:00Z", `{}`))

	hosts, err := s.hosts(context.Background(), "", matchIs, "oldest")
	if err != nil {
		t.Fatal(err)
	}

	if len(hosts) != 2 || hosts[0].MachineID != hostB || hosts[0].OldestRecord.Kind != "dpkg" ||
		!hosts[0].OldestRecord.GeneratedAt.Before(hosts[0].LastGeneratedAt) {
		t.Errorf("hosts = %+v, want the host whose dpkg record is a month old first, with that record as its oldest", hosts)
	}
}

func TestHostDeletedFromLatestDropsOutOfTheHosts(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`))

	mustExec(t, s, "DELETE FROM latest WHERE machine_id = '"+hostA+"'")

	if hosts := mustHosts(t, s); len(hosts) != 0 {
		t.Errorf("hosts = %+v, want none: the records of the only host were deleted", hosts)
	}
}
