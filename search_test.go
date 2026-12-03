package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func TestSearchFindsAnObjectAndCountsItsHosts(t *testing.T) {
	h, s := mustHandler(t)
	pkg := `{"packages":[{"name":"openssl","version":"3.0.1","source_name":"openssl"},{"name":"bash","version":"5.2"}]}`
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", pkg))
	mustPost(t, h, line(hostB, "dpkg", "2026-12-01T00:00:00Z", pkg))

	for _, tc := range []struct {
		q      string
		prefix bool
	}{{"openssl", false}, {"open", true}} {
		matches := mustSearch(t, s, tc.q, tc.prefix)
		if len(matches) != 1 || matches[0].Hosts != 2 || matches[0].Object.Get("version").Text() != "3.0.1" {
			t.Fatalf("search %q (prefix %v) = %+v, want openssl 3.0.1 on 2 hosts", tc.q, tc.prefix, matches)
		}
		if hosts := getFound(t, h, matches[0]); len(hosts) != 2 {
			t.Errorf("hosts of openssl 3.0.1 = %+v, want both", hosts)
		}
	}
}

func TestPatchedHostDropsOutOfTheSearch(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl","version":"3.0.1"}]}`))
	mustPost(t, h, line(hostB, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl","version":"3.0.1"}]}`))

	mustPost(t, h, line(hostB, "dpkg", "2026-12-02T00:00:00Z", `{"packages":[{"name":"openssl","version":"3.0.2"}]}`))

	got := map[string]int{}
	for _, m := range mustSearch(t, s, "openssl", false) {
		got[m.Object.Get("version").Text()] = m.Hosts
	}
	if len(got) != 2 || got["3.0.1"] != 1 || got["3.0.2"] != 1 {
		t.Errorf("hosts by openssl version = %v, want 3.0.1 and 3.0.2 on one host each", got)
	}
}

func TestDeletedHostDropsOutOfTheSearch(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl","version":"3.0.1"}]}`))

	if _, err := s.pool.Exec(context.Background(), "DELETE FROM latest WHERE machine_id = $1", hostA); err != nil {
		t.Fatal(err)
	}

	if matches := mustSearch(t, s, "openssl", false); len(matches) != 0 {
		t.Errorf("search = %+v after the host was deleted, want nothing", matches)
	}
}

func TestPerHostPropertiesFoldIntoOneRow(t *testing.T) {
	h, s := mustHandler(t)
	for i := range foldOver + 1 {
		system := fmt.Sprintf(`{"system":{"vendor":"Dell Inc.","product":"PowerEdge R650","serial":"SN%04d"}}`, i)
		mustPost(t, h, line(fmt.Sprintf("%032x", i+1), "dmi", "2026-12-01T00:00:00Z", system))
	}

	rows := mustSearch(t, s, "PowerEdge R650", false)

	if len(rows) != 1 || rows[0].Hosts != foldOver+1 || !slices.Contains(rows[0].PerHost, "serial") || !rows[0].Object.Get("serial").IsMissing() {
		t.Fatalf("rows = %+v, want one row of %d hosts with serial per host", rows, foldOver+1)
	}
	hosts := getFound(t, h, rows[0])
	if len(hosts) != foldOver+1 || hosts[0].Own["serial"] == hosts[1].Own["serial"] || hosts[0].Own["serial"] == "" {
		t.Errorf("hosts = %+v, want all, each with its own serial", hosts)
	}
}

func TestPerHostPropertiesFoldBesideAnObjectEveryHostShares(t *testing.T) {
	h, s := mustHandler(t)
	for i := range foldOver + 1 {
		net := fmt.Sprintf(`{"interfaces":[{"name":"docker0","mac_address":"02:42:00:00:00:%02x"}],`+
			`"addresses":[{"interface":"docker0","address":"172.17.0.1","prefix_length":16}]}`, i)
		mustPost(t, h, line(fmt.Sprintf("%032x", i+1), "net", "2026-12-01T00:00:00Z", net))
	}

	rows := mustSearch(t, s, "docker0", false)

	if len(rows) != 2 || rows[0].Hosts != foldOver+1 || rows[1].Hosts != foldOver+1 {
		t.Fatalf("rows = %+v, want two rows of %d hosts: the interface, its MAC address per host, and the address", rows, foldOver+1)
	}
}

func TestHostsAreFoundByName(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`))

	for name, want := range map[string]int{"node": 1, "ode": 0, "": 1} {
		hosts, err := s.hosts(context.Background(), name, true, "host")
		if err != nil {
			t.Fatal(err)
		}
		if len(hosts) != want {
			t.Errorf("hosts starting with %q = %+v, want %d of node01", name, hosts, want)
		}
	}
}

func TestHostsWithARecordNoLongerGeneratedComeFirst(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-02T00:00:00Z", `{}`))
	mustPost(t, h, line(hostB, "os", "2026-12-02T00:00:00Z", `{}`))
	mustPost(t, h, line(hostB, "dpkg", "2026-11-01T00:00:00Z", `{}`))

	hosts, err := s.hosts(context.Background(), "", false, "oldest")
	if err != nil {
		t.Fatal(err)
	}

	if len(hosts) != 2 || hosts[0].MachineID != hostB || hosts[0].OldestRecord.Kind != "dpkg" ||
		!hosts[0].OldestRecord.GeneratedAt.Before(hosts[0].LastGeneratedAt) {
		t.Errorf("hosts = %+v, want the host whose dpkg record is a month old first, with that record as its oldest", hosts)
	}
}

func mustSearch(t *testing.T, s *store, q string, prefix bool) []searchRow {
	t.Helper()
	matches, _, err := s.search(context.Background(), q, prefix)
	if err != nil {
		t.Fatal(err)
	}
	return matches
}
