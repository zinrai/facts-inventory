package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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
		if hosts := mustFound(t, h, matches[0]); len(hosts) != 2 {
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
	if hosts := mustFound(t, h, mustSearch(t, s, "3.0.1", matchIs)[0]); len(hosts) != 1 || hosts[0].MachineID != hostA {
		t.Errorf("hosts of 3.0.1 = %+v, want the host that was not patched alone", hosts)
	}
}

func TestHostsThatDifferInWhatTheirRecordNamesPerHostAreOneRow(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		system := fmt.Sprintf(`{"system":{"vendor":"Dell Inc.","product":"PowerEdge R650","serial":"SN%04d"}}`, i)
		mustPost(t, h, lineOf(i+1, "dmi", `["serial","uuid"]`, system))
	}

	rows := mustSearch(t, s, "PowerEdge R650", matchIs)

	if len(rows) != 1 || rows[0].Hosts != 3 || !slices.Equal(rows[0].PerHost, []string{"serial"}) || !rows[0].Object.Get("serial").IsMissing() {
		t.Fatalf("rows = %+v, want one row of 3 hosts, without the serial each has its own of", rows)
	}
	hosts := mustFound(t, h, rows[0])
	if len(hosts) != 3 || hosts[0].Host != "node01" || hosts[2].Host != "node03" {
		t.Errorf("hosts = %+v, want all three by name", hosts)
	}
}

func TestHostIsFoundByAValueOfItsOwn(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		system := fmt.Sprintf(`{"system":{"vendor":"Dell Inc.","product":"PowerEdge R650","serial":"SN%04d"}}`, i)
		mustPost(t, h, lineOf(i+1, "dmi", `["serial"]`, system))
	}

	rows := mustSearch(t, s, "SN0001", matchIs)

	if len(rows) != 1 || rows[0].Hosts != 1 {
		t.Fatalf("rows = %+v, want one row of the one host with that serial", rows)
	}
	if hosts := mustFound(t, h, rows[0]); len(hosts) != 1 || hosts[0].Host != "node02" {
		t.Errorf("hosts = %+v, want node02 alone, not the other servers of its model", hosts)
	}
}

func TestHostWithTwoObjectsThatDifferPerHostIsCountedOnce(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		disks := fmt.Sprintf(`{"disks":[{"model":"MZ7L3480","serial":"A%04d"},{"model":"MZ7L3480","serial":"B%04d"}]}`, i, i)
		mustPost(t, h, lineOf(i+1, "block", `["serial"]`, disks))
	}

	rows := mustSearch(t, s, "MZ7L3480", matchIs)

	if len(rows) != 1 || rows[0].Hosts != 3 {
		t.Fatalf("rows = %+v, want one row of 3 hosts, each with two disks of the model", rows)
	}
	if hosts := mustFound(t, h, rows[0]); len(hosts) != 3 {
		t.Errorf("hosts = %+v, want each host once", hosts)
	}
	if rows := mustSearch(t, s, "0002", matchContains); len(rows) != 1 || rows[0].Hosts != 1 {
		t.Errorf("rows for the serials with 0002 = %+v, want the one host that has both, once", rows)
	}
}

func TestPerHostPropertyDeepInAnObjectDoesNotKeepHostsApart(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		memory := fmt.Sprintf(`{"summary":{"type":"DDR4","modules":[{"locator":"A1","serial":"M%04d"}]}}`, i)
		mustPost(t, h, lineOf(i+1, "memory", `["serial"]`, memory))
	}

	rows := mustSearch(t, s, "DDR4", matchIs)

	if len(rows) != 1 || rows[0].Hosts != 3 {
		t.Errorf("rows = %+v, want one row of 3 hosts: their summaries differ only in the serials of the modules listed in them", rows)
	}
}

func TestHostsWithoutPerHostNamedAreARowEach(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		mustPost(t, h, line(fmt.Sprintf("%032x", i+1), "dmi", "2026-12-01T00:00:00Z", fmt.Sprintf(`{"system":{"product":"PowerEdge R650","serial":"SN%04d"}}`, i)))
	}

	if rows := mustSearch(t, s, "PowerEdge R650", matchIs); len(rows) != 3 {
		t.Errorf("rows = %+v, want a row for each host: nothing said their serials are their own", rows)
	}
}

func TestHostThatPatchesOnePackageIsStillCountedOnceForThoseItKept(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"bash","version":"5.2"},{"name":"openssl","version":"3.0.1"}]}`))

	mustPost(t, h, line(hostA, "dpkg", "2026-12-02T00:00:00Z", `{"packages":[{"name":"bash","version":"5.2"},{"name":"openssl","version":"3.0.2"}]}`))

	if rows := mustSearch(t, s, "bash", matchIs); len(rows) != 1 || rows[0].Hosts != 1 {
		t.Errorf("bash = %+v, want the one host, counted once", rows)
	}
}

func TestHostWhoseOwnValueChangedIsFoundByTheNewOneAlone(t *testing.T) {
	h, s := mustHandler(t)
	system := `{"system":{"product":"PowerEdge R650","serial":%q}}`
	mustPost(t, h, line(hostA, "dmi", "2026-12-01T00:00:00Z", fmt.Sprintf(system, "SN-OLD")))

	mustPost(t, h, perHostLine(hostA, "dmi", "2026-12-02T00:00:00Z", `["serial"]`, fmt.Sprintf(system, "SN-OLD")))
	mustPost(t, h, perHostLine(hostA, "dmi", "2026-12-03T00:00:00Z", `["serial"]`, fmt.Sprintf(system, "SN-NEW")))

	if rows := mustSearch(t, s, "SN-OLD", matchIs); len(rows) != 0 {
		t.Errorf("rows for the serial the host had = %+v, want none", rows)
	}
	if rows := mustSearch(t, s, "SN-NEW", matchIs); len(rows) != 1 || rows[0].Hosts != 1 {
		t.Errorf("rows for the serial the host has = %+v, want its one row", rows)
	}
}

func TestObjectFoundByASharedValueAndByAnOwnValueIsOneRowOfAllItsHosts(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 2 {
		mustPost(t, h, lineOf(i+1, "net", `["address"]`, fmt.Sprintf(`{"interfaces":[{"name":"eth0","address":"eth0-%d"}]}`, i)))
	}

	rows := mustSearch(t, s, "eth0", matchPrefix)

	if len(rows) != 1 || rows[0].Hosts != 2 {
		t.Errorf("rows = %+v, want the interface once, with both hosts", rows)
	}
}

func TestSearchStopsAtItsLimitAndTellsThatItWasCut(t *testing.T) {
	h, _ := mustHandler(t)
	var packages []string
	for i := range searchLimit + 1 {
		packages = append(packages, fmt.Sprintf(`{"name":"p%d","status":"installed"}`, i))
	}
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[`+strings.Join(packages, ",")+`]}`))

	var cut, whole struct {
		Rows      []json.RawMessage `json:"rows"`
		Truncated bool              `json:"truncated"`
	}
	mustDecode(t, get(t, h, "/api/search?q=installed"), &cut)
	mustDecode(t, get(t, h, "/api/search?q=p7"), &whole)

	if len(cut.Rows) != searchLimit || !cut.Truncated {
		t.Errorf("search of %d objects = %d rows, truncated %v; want %d and told that it was cut", searchLimit+1, len(cut.Rows), cut.Truncated, searchLimit)
	}
	if len(whole.Rows) != 1 || whole.Truncated {
		t.Errorf("search of one object = %d rows, truncated %v; want 1 and not cut", len(whole.Rows), whole.Truncated)
	}
}

func TestValueTooLongToFindIsStoredAndTheRestOfItsObjectIsFound(t *testing.T) {
	h, s := mustHandler(t)
	long := strings.Repeat("0123456789abcdef", 400)
	var disks []string
	for i := range 200 {
		disks = append(disks, fmt.Sprintf(`{"model":"ST16000","serial":"SER%04d-%s"}`, i, long[:40]))
	}

	mustPost(t, h, line(hostA, "x", "2026-12-01T00:00:00Z", `{"things":[{"name":"licence","text":"`+long+`"}]}`))
	mustPost(t, h, perHostLine(hostA, "block", "2026-12-01T00:00:00Z", `["serial","note"]`, `{"devices":[`+strings.Join(disks, ",")+`,{"model":"ST16000","note":"`+long+`"}]}`))

	if rows := mustSearch(t, s, "licence", matchIs); len(rows) != 1 {
		t.Errorf("rows for the name beside the long text = %+v, want its object", rows)
	}
	if rows := mustSearch(t, s, long, matchIs); len(rows) != 0 {
		t.Errorf("rows for the long text = %+v, want none: it is not findable", rows)
	}
	if rows := mustSearch(t, s, "SER0199-"+long[:40], matchIs); len(rows) != 1 || rows[0].Hosts != 1 {
		t.Errorf("rows for the serial of the last of 200 disks = %+v, want the host", rows)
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

func TestRecordThatComesToNameAPropertyPerHostIsMadeSearchableAgain(t *testing.T) {
	h, s := mustHandler(t)
	system := `{"system":{"product":"PowerEdge R650","serial":"SN%04d"}}`
	for i := range 3 {
		mustPost(t, h, line(fmt.Sprintf("%032x", i+1), "dmi", "2026-12-01T00:00:00Z", fmt.Sprintf(system, i)))
	}

	for i := range 3 {
		newer := strings.Replace(lineOf(i+1, "dmi", `["serial"]`, fmt.Sprintf(system, i)), "2026-12-01", "2026-12-02", 1)
		mustPost(t, h, newer)
	}

	if rows := mustSearch(t, s, "PowerEdge R650", matchIs); len(rows) != 1 || rows[0].Hosts != 3 {
		t.Errorf("rows = %+v, want one row of 3 hosts: their data is as it was, and their producer now says the serial is their own", rows)
	}
}

func TestTwoHostsOfOneRequestThatLoseAnObjectAreBothOffItsCount(t *testing.T) {
	h, s := mustHandler(t)
	was := `{"packages":[{"name":"openssl","version":"3.0.1"}]}`
	is := `{"packages":[{"name":"openssl","version":"3.0.2"}]}`
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", was)+line(hostB, "dpkg", "2026-12-01T00:00:00Z", was))

	mustPost(t, h, line(hostA, "dpkg", "2026-12-02T00:00:00Z", is)+line(hostB, "dpkg", "2026-12-02T00:00:00Z", is))

	rows := mustSearch(t, s, "openssl", matchIs)
	if len(rows) != 1 || rows[0].Hosts != 2 || rows[0].Object.Get("version").Text() != "3.0.2" {
		t.Errorf("rows = %+v, want 3.0.2 on both hosts and 3.0.1 on none", rows)
	}
}

// What the tests read of an object.

func (n node) IsMissing() bool { return n.kind == missingNode }
func (n node) Text() string    { return n.scalar }

func (n node) Get(key string) node {
	for _, m := range n.members {
		if m.Key == key {
			return m.Value
		}
	}
	return node{}
}
