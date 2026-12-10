package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHostsAreFoundByName(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`))
	// A name after node01 in the order of names: a start of a name is not
	// everything from it on.
	mustPost(t, h, strings.Replace(line(hostB, "os", "2026-12-01T00:00:00Z", `{}`), "node01", "zeta01", 1))

	for _, tc := range []struct {
		name string
		m    match
		want int
	}{{"node01", matchIs, 1}, {"node", matchIs, 0}, {"node", matchPrefix, 1}, {"ode", matchPrefix, 0}} {
		hosts := mustHosts(t, s, hostsAsked{name: tc.name, match: tc.m})
		if len(hosts) != tc.want {
			t.Errorf("hosts whose name %s %q = %+v, want %d of node01", tc.m, tc.name, hosts, tc.want)
		}
	}
}

func TestOfTheHostsBehindTheOneWithTheOldestRecordComesFirst(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-02T00:00:00Z", `{}`))
	mustPost(t, h, line(hostB, "os", "2026-12-02T00:00:00Z", `{}`))
	mustPost(t, h, line(hostB, "dpkg", "2026-11-01T00:00:00Z", `{}`))

	hosts := mustHosts(t, s, hostsAsked{before: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)})

	if len(hosts) != 2 || hosts[0].MachineID != hostB || hosts[0].OldestRecord.Kind != "dpkg" ||
		!hosts[0].OldestRecord.GeneratedAt.Before(hosts[0].LastGeneratedAt) {
		t.Errorf("hosts = %+v, want the host whose dpkg record is a month old first, with that record as its oldest", hosts)
	}
}

func TestOnlyHostsWithARecordGeneratedBeforeATimeAreAnswered(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-02T00:00:00Z", `{}`))
	mustPost(t, h, line(hostB, "os", "2026-12-02T00:00:00Z", `{}`))
	mustPost(t, h, line(hostB, "dpkg", "2026-11-01T00:00:00Z", `{}`))

	hosts := mustHosts(t, s, hostsAsked{before: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})

	if len(hosts) != 1 || hosts[0].MachineID != hostB {
		t.Errorf("hosts with a record generated before 12-01 = %+v, want the one whose dpkg record is of 11-01 alone", hosts)
	}
}

func TestDeletedHostIsGoneFromTheHostsTheRecordsAndTheSearch(t *testing.T) {
	h, s := mustHandler(t)
	pkg := `{"packages":[{"name":"openssl","version":"3.0.1"}]}`
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", pkg)+line(hostB, "dpkg", "2026-12-01T00:00:00Z", pkg))

	mustDelete(t, h, hostA)

	if hosts := mustHosts(t, s, hostsAsked{name: "node01", match: matchIs}); len(hosts) != 1 || hosts[0].MachineID != hostB {
		t.Errorf("hosts = %+v, want the host that was not deleted alone", hosts)
	}
	if lines := latestLines(t, s, hostA); len(lines) != 0 {
		t.Errorf("records of the deleted host = %q, want none", lines)
	}
	if rows := mustSearch(t, s, "openssl", matchIs); len(rows) != 1 || rows[0].hosts != 1 {
		t.Errorf("search = %+v, want openssl on the one host left", rows)
	}
}

func TestHostsAskedForWithALimitAreTheFirstOfThemInTheirOrder(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, strings.Replace(line(hostA, "os", "2026-12-01T00:00:00Z", `{}`), "node01", "node02", 1))
	mustPost(t, h, line(hostB, "os", "2026-12-01T00:00:00Z", `{}`))

	first := mustHosts(t, s, hostsAsked{name: "node", match: matchPrefix, limit: 1})
	all := mustHosts(t, s, hostsAsked{name: "node", match: matchPrefix})

	if len(first) != 1 || first[0].Host != "node01" || len(all) != 2 {
		t.Errorf("hosts with a limit of 1 = %+v, without = %+v, want node01 alone and both", first, all)
	}
}

func TestHostsThatSentNothingSinceATimeComeTheLongestSilentFirst(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, strings.Replace(line(hostA, "os", "2026-12-01T00:00:00Z", `{}`), "node01", "zeta01", 1))
	mustPost(t, h, line(hostB, "os", "2026-12-01T00:00:00Z", `{}`))

	silent := mustHosts(t, s, hostsAsked{receivedBefore: time.Now().Add(time.Hour)})
	sending := mustHosts(t, s, hostsAsked{receivedBefore: time.Now().Add(-time.Hour)})

	if len(silent) != 2 || silent[0].MachineID != hostA || len(sending) != 0 {
		t.Errorf("hosts that sent nothing since an hour from now = %+v, since an hour ago = %+v, want zeta01, which sent first, before node01, and none", silent, sending)
	}
}

func TestOfTheHostsAskedForOnlyThoseThatSentSinceATimeAreLeft(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-11-01T00:00:00Z", `{}`))
	behind := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	sending := mustHosts(t, s, hostsAsked{before: behind, receivedSince: time.Now().Add(-time.Hour)})
	gone := mustHosts(t, s, hostsAsked{before: behind, receivedSince: time.Now().Add(time.Hour)})

	if len(sending) != 1 || len(gone) != 0 {
		t.Errorf("hosts behind that sent since an hour ago = %+v, since an hour from now = %+v, want the host and none", sending, gone)
	}
}

func TestHostsThatSentSinceATimeAreNotGivenOutByThatAlone(t *testing.T) {
	h, _ := mustHandler(t)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/hosts?received_since=2026-12-01T00:00:00Z", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("hosts by received_since alone answered %d, want 400: they are nearly every host", rec.Code)
	}
}

func TestHostDeletedAndSendingAgainBeforeTheSearchKnowsIsCountedOnce(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", openssl301)+line(hostB, "dpkg", "2026-12-01T00:00:00Z", openssl301))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/api/hosts/"+hostA, nil))
	post(h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", openssl301))
	mustMakeSearchable(t, s)

	rows := mustSearch(t, s, "openssl", matchIs)
	if len(rows) != 1 || rows[0].hosts != 2 {
		t.Fatalf("rows = %+v, want openssl on 2 hosts: the one that was deleted is there again, once", rows)
	}
	if hosts, links := mustFound(t, h, rows[0]), countRows(t, s, "host_objects"); len(hosts) != 2 || links != 2 {
		t.Errorf("hosts = %+v, links = %d; want 2 and 2", hosts, links)
	}
}
