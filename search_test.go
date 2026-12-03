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
		q string
		m match
	}{{"openssl", matchIs}, {"open", matchPrefix}, {"pens", matchContains}} {
		matches := mustSearch(t, s, tc.q, tc.m)
		if len(matches) != 1 || matches[0].Hosts != 2 || matches[0].Object.Get("version").Text() != "3.0.1" {
			t.Fatalf("search %q (%s) = %+v, want openssl 3.0.1 on 2 hosts", tc.q, tc.m, matches)
		}
		if hosts := getFound(t, h, matches[0]); len(hosts) != 2 {
			t.Errorf("hosts of openssl 3.0.1 = %+v, want both", hosts)
		}
	}
}

func TestWhatLIKEReadsAsAWildcardIsSearchedForAsItIsTyped(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"lib_100%"},{"name":"libx1000"}]}`))

	for _, q := range []string{"b_1", "0%", "%"} {
		matches := mustSearch(t, s, q, matchContains)
		if len(matches) != 1 || matches[0].Object.Get("name").Text() != "lib_100%" {
			t.Errorf("search for what contains %q = %+v, want lib_100%% alone", q, matches)
		}
	}
}

func TestPatchedHostDropsOutOfTheSearch(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl","version":"3.0.1"}]}`))
	mustPost(t, h, line(hostB, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl","version":"3.0.1"}]}`))

	mustPost(t, h, line(hostB, "dpkg", "2026-12-02T00:00:00Z", `{"packages":[{"name":"openssl","version":"3.0.2"}]}`))

	got := map[string]int{}
	for _, m := range mustSearch(t, s, "openssl", matchIs) {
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

	if matches := mustSearch(t, s, "openssl", matchIs); len(matches) != 0 {
		t.Errorf("search = %+v after the host was deleted, want nothing", matches)
	}
}

func TestPerHostPropertiesFoldIntoOneRow(t *testing.T) {
	h, s := mustHandler(t)
	for i := range foldOver + 1 {
		system := fmt.Sprintf(`{"system":{"vendor":"Dell Inc.","product":"PowerEdge R650","serial":"SN%04d"}}`, i)
		mustPost(t, h, line(fmt.Sprintf("%032x", i+1), "dmi", "2026-12-01T00:00:00Z", system))
	}

	rows := mustSearch(t, s, "PowerEdge R650", matchIs)

	if len(rows) != 1 || rows[0].Hosts != foldOver+1 || !slices.Contains(rows[0].PerHost, "serial") || !rows[0].Object.Get("serial").IsMissing() {
		t.Fatalf("rows = %+v, want one row of %d hosts with serial per host", rows, foldOver+1)
	}
	hosts := getFound(t, h, rows[0])
	if len(hosts) != foldOver+1 || hosts[0].Own["serial"] == hosts[1].Own["serial"] || hosts[0].Own["serial"] == "" {
		t.Errorf("hosts = %+v, want all, each with its own serial", hosts)
	}
}

func TestAHostWithTwoObjectsOfAFoldedRowIsCountedOnce(t *testing.T) {
	h, s := mustHandler(t)
	for i := range foldOver + 1 {
		disks := fmt.Sprintf(`{"disks":[{"model":"MZ7L3480","serial":"A%04d"},{"model":"MZ7L3480","serial":"B%04d"}]}`, i, i)
		mustPost(t, h, line(fmt.Sprintf("%032x", i+1), "block", "2026-12-01T00:00:00Z", disks))
	}

	rows := mustSearch(t, s, "MZ7L3480", matchIs)

	if len(rows) != 1 || rows[0].Hosts != foldOver+1 {
		t.Fatalf("rows = %+v, want one row of %d hosts, each with two disks of the model", rows, foldOver+1)
	}
}

func TestPerHostPropertiesFoldBesideAnObjectEveryHostShares(t *testing.T) {
	h, s := mustHandler(t)
	for i := range foldOver + 1 {
		net := fmt.Sprintf(`{"interfaces":[{"name":"docker0","mac_address":"02:42:00:00:00:%02x"}],`+
			`"addresses":[{"interface":"docker0","address":"172.17.0.1","prefix_length":16}]}`, i)
		mustPost(t, h, line(fmt.Sprintf("%032x", i+1), "net", "2026-12-01T00:00:00Z", net))
	}

	rows := mustSearch(t, s, "docker0", matchIs)

	if len(rows) != 2 || rows[0].Hosts != foldOver+1 || rows[1].Hosts != foldOver+1 {
		t.Fatalf("rows = %+v, want two rows of %d hosts: the interface, its MAC address per host, and the address", rows, foldOver+1)
	}
}

func mustSearch(t *testing.T, s *store, q string, m match) []searchRow {
	t.Helper()
	matches, _, err := s.search(context.Background(), q, m)
	if err != nil {
		t.Fatal(err)
	}
	return matches
}
