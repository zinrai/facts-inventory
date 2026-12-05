package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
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
	}{{"openssl", matchIs}, {"open", matchPrefix}} {
		matches := mustSearch(t, s, tc.q, tc.m)
		if len(matches) != 1 || matches[0].Hosts != 2 || matches[0].Object.Get("version").Text() != "3.0.1" {
			t.Fatalf("search %q (%s) = %+v, want openssl 3.0.1 on 2 hosts", tc.q, tc.m, matches)
		}
		if hosts := mustFound(t, h, matches[0]); len(hosts) != 2 {
			t.Errorf("hosts of openssl 3.0.1 = %+v, want both", hosts)
		}
	}
}

func TestAStartIsSearchedForAsItIsTyped(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"lib_100%"},{"name":"libx1000"}]}`))

	for _, q := range []string{"lib_", "lib_100%"} {
		matches := mustSearch(t, s, q, matchPrefix)
		if len(matches) != 1 || matches[0].Object.Get("name").Text() != "lib_100%" {
			t.Errorf("search for what starts with %q = %+v, want lib_100%% alone", q, matches)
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

func TestServersOfOneModelAreARowEachWithTheirSerial(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		mustPost(t, h, lineOf(i+1, "dmi", fmt.Sprintf(`{"system":{"vendor":"Dell Inc.","product":"PowerEdge R650","serial":"SN%04d"}}`, i)))
	}

	rows := mustSearch(t, s, "PowerEdge R650", matchIs)

	if len(rows) != 3 || rows[0].Hosts != 1 || rows[0].Object.Get("serial").Text() != "SN0000" {
		t.Fatalf("rows = %+v, want a row for each server, whole: nothing here knows that a serial tells two of a model apart", rows)
	}
	if hosts := mustFound(t, h, rows[2]); len(hosts) != 1 || hosts[0].Host != "node03" {
		t.Errorf("hosts of the third row = %+v, want node03 alone", hosts)
	}
}

func TestWhatARecordOfBeforeNamesPerHostIsNotRead(t *testing.T) {
	h, s := mustHandler(t)
	system := `{"system":{"product":"PowerEdge R650","serial":"SN%04d"}}`

	mustPost(t, h, perHostLine(hostA, "dmi", "2026-12-01T00:00:00Z", `["serial"]`, fmt.Sprintf(system, 1)))
	mustPost(t, h, perHostLine(hostB, "dmi", "2026-12-01T00:00:00Z", `["serial"]`, fmt.Sprintf(system, 2)))

	if rows := mustSearch(t, s, "PowerEdge R650", matchIs); len(rows) != 2 || rows[0].Object.Get("serial").IsMissing() {
		t.Errorf("rows = %+v, want a row for each server with its serial: a record of hostfacts v0.4.0 is taken as any other", rows)
	}
}

func TestHostIsFoundByAValueOfItsOwn(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		system := fmt.Sprintf(`{"system":{"vendor":"Dell Inc.","product":"PowerEdge R650","serial":"SN%04d"}}`, i)
		mustPost(t, h, lineOf(i+1, "dmi", system))
	}

	rows := mustSearch(t, s, "SN0001", matchIs)

	if len(rows) != 1 || rows[0].Hosts != 1 {
		t.Fatalf("rows = %+v, want one row of the one host with that serial", rows)
	}
	if hosts := mustFound(t, h, rows[0]); len(hosts) != 1 || hosts[0].Host != "node02" {
		t.Errorf("hosts = %+v, want node02 alone, not the other servers of its model", hosts)
	}
}

func TestHostWithTwoOfAnObjectIsCountedOnce(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		mustPost(t, h, lineOf(i+1, "block", `{"disks":[{"model":"MZ7L3480"},{"model":"MZ7L3480"}]}`))
	}

	rows := mustSearch(t, s, "MZ7L3480", matchIs)

	if len(rows) != 1 || rows[0].Hosts != 3 {
		t.Fatalf("rows = %+v, want one row of 3 hosts, each with two disks of the model", rows)
	}
	if hosts := mustFound(t, h, rows[0]); len(hosts) != 3 {
		t.Errorf("hosts = %+v, want each host once", hosts)
	}
}

func TestObjectWithoutAStringOfItsOwnIsNotKept(t *testing.T) {
	h, s := mustHandler(t)

	mustPost(t, h, line(hostA, "cpu", "2026-12-01T00:00:00Z", `{"logical_cpus":48,"packages":[{"model":"XEON 4410Y","cores":12}]}`))

	if n := countRows(t, s, "objects"); n != 1 {
		t.Errorf("objects = %d, want the package alone: the object that counts the CPUs has nothing a search is for", n)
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

func TestHostWhoseSerialChangedIsFoundByTheNewOneAlone(t *testing.T) {
	h, s := mustHandler(t)
	system := `{"system":{"product":"PowerEdge R650","serial":%q}}`
	mustPost(t, h, line(hostA, "dmi", "2026-12-01T00:00:00Z", fmt.Sprintf(system, "SN-OLD")))

	mustPost(t, h, line(hostA, "dmi", "2026-12-02T00:00:00Z", fmt.Sprintf(system, "SN-NEW")))

	if rows := mustSearch(t, s, "SN-OLD", matchIs); len(rows) != 0 {
		t.Errorf("rows for the serial the host had = %+v, want none", rows)
	}
	if rows := mustSearch(t, s, "SN-NEW", matchIs); len(rows) != 1 || rows[0].Hosts != 1 {
		t.Errorf("rows for the serial the host has = %+v, want its one row", rows)
	}
	if n := countRows(t, s, "objects"); n != 1 {
		t.Errorf("objects = %d, want the one the host has: what no host has any more is deleted, or a fleet keeps every disk it ever had", n)
	}
}

func TestObjectsSeveralHostsHaveComeBeforeAMultitudeOneHostEachHas(t *testing.T) {
	h, s := mustHandler(t)
	var disks []string
	for i := range searchLimit + 100 {
		disks = append(disks, fmt.Sprintf(`{"maker":"Samsung","serial":"S%05d"}`, i))
	}
	mustPost(t, h, lineOf(1, "block", `{"disks":[`+strings.Join(disks, ",")+`]}`))
	mustPost(t, h, lineOf(2, "block", `{"disks":[{"maker":"Samsung","size":"480G"}]}`)+lineOf(3, "block", `{"disks":[{"maker":"Samsung","size":"480G"}]}`))

	rows, truncated, err := s.search(context.Background(), "Samsung", matchIs)

	if err != nil || len(rows) != searchLimit || !truncated {
		t.Fatalf("search = %d rows, truncated %v, %v; want %d and told that it was cut", len(rows), truncated, err, searchLimit)
	}
	if rows[0].Hosts != 2 || rows[0].Object.Get("size").Text() != "480G" {
		t.Errorf("first row = %+v, want the disk two hosts have: it must not be lost among those one host has", rows[0])
	}
}

func TestObjectIsFoundWhetherOneHostHasItOrSeveral(t *testing.T) {
	h, s := mustHandler(t)
	has := `{"packages":[{"name":"openssl","version":"3.0.1"}]}`
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", has))
	one := mustSearch(t, s, "openssl", matchIs)

	mustPost(t, h, line(hostB, "dpkg", "2026-12-01T00:00:00Z", has))
	two := mustSearch(t, s, "openssl", matchIs)

	mustPost(t, h, line(hostB, "dpkg", "2026-12-02T00:00:00Z", `{"packages":[]}`))
	oneAgain := mustSearch(t, s, "openssl", matchIs)

	for i, rows := range [][]searchRow{one, two, oneAgain} {
		if want := []int{1, 2, 1}[i]; len(rows) != 1 || rows[0].Hosts != want {
			t.Errorf("after step %d: rows = %+v, want openssl once with %d hosts", i+1, rows, want)
		}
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
	mustPost(t, h, line(hostA, "block", "2026-12-01T00:00:00Z", `{"devices":[`+strings.Join(disks, ",")+`,{"model":"ST16000","note":"`+long+`"}]}`))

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

func TestHostsThatGainAndLoseOneObjectAtOnceLeaveItsCountRight(t *testing.T) {
	h, s := mustHandler(t)
	const hosts, rounds = 8, 20
	with, without := `{"packages":[{"name":"openssl","version":"3.0.1"}]}`, `{"packages":[]}`
	at := func(n int, data string, minute int) string {
		return strings.Replace(lineOf(n+1, "dpkg", data), "2026-12-01T00:00:00Z", fmt.Sprintf("2026-12-01T00:%02d:00Z", minute), 1)
	}
	failed := make(chan string, hosts*rounds)
	var wg sync.WaitGroup
	for n := range hosts {
		wg.Go(func() {
			for round := range rounds {
				// Half of the hosts gain the object while the other half
				// lose it, so that the last host to lose it deletes it as
				// another stores it.
				data := []string{with, without}[(round+n)%2]
				if resp := post(h, at(n, data, round)); resp.Code != http.StatusOK {
					failed <- fmt.Sprintf("host %d round %d: %d %s", n+1, round, resp.Code, resp.Body.String())
				}
			}
		})
	}
	wg.Wait()
	close(failed)
	for n := range hosts {
		mustPost(t, h, at(n, with, rounds))
	}

	for f := range failed {
		t.Error(f)
	}
	if rows := mustSearch(t, s, "openssl", matchIs); len(rows) != 1 || rows[0].Hosts != hosts {
		t.Errorf("rows = %+v, want openssl once with all %d hosts, which all have it in the end", rows, hosts)
	}
	if objects, links := countRows(t, s, "objects"), countRows(t, s, "host_objects"); objects != 1 || links != hosts {
		t.Errorf("objects = %d, links = %d; want 1 and %d", objects, links, hosts)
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
