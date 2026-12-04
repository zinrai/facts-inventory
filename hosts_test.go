package main

import (
	"testing"
	"time"
)

func TestHostsAreFoundByName(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`))

	for _, tc := range []struct {
		name string
		m    match
		want int
	}{{"node01", matchIs, 1}, {"node", matchIs, 0}, {"node", matchPrefix, 1}, {"ode", matchPrefix, 0}, {"ode", matchContains, 1}} {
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

func TestHostDeletedFromLatestDropsOutOfTheHosts(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`))

	mustExec(t, s, "DELETE FROM latest WHERE machine_id = '"+hostA+"'")

	if hosts := mustHosts(t, s, hostsAsked{name: "node01", match: matchIs}); len(hosts) != 0 {
		t.Errorf("hosts = %+v, want none: the records of the only host were deleted", hosts)
	}
}
