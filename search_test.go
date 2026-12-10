package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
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
		if len(matches) != 1 || matches[0].hosts != 2 || textOf(matches[0].object, "version") != "3.0.1" {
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
		if len(matches) != 1 || textOf(matches[0].object, "name") != "lib_100%" {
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
		got[textOf(m.object, "version")] = m.hosts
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

	if len(rows) != 3 || rows[0].hosts != 1 || textOf(rows[0].object, "serial") != "SN0000" {
		t.Fatalf("rows = %+v, want a row for each server, whole: nothing here knows that a serial tells two of a model apart", rows)
	}
	if hosts := mustFound(t, h, rows[2]); len(hosts) != 1 || hosts[0].Host != "node03" {
		t.Errorf("hosts of the third row = %+v, want node03 alone", hosts)
	}
}

func TestHostIsFoundByAValueOfItsOwn(t *testing.T) {
	h, s := mustHandler(t)
	for i := range 3 {
		system := fmt.Sprintf(`{"system":{"vendor":"Dell Inc.","product":"PowerEdge R650","serial":"SN%04d"}}`, i)
		mustPost(t, h, lineOf(i+1, "dmi", system))
	}

	rows := mustSearch(t, s, "SN0001", matchIs)

	if len(rows) != 1 || rows[0].hosts != 1 {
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

	if len(rows) != 1 || rows[0].hosts != 3 {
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

	if rows := mustSearch(t, s, "bash", matchIs); len(rows) != 1 || rows[0].hosts != 1 {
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
	if rows := mustSearch(t, s, "SN-NEW", matchIs); len(rows) != 1 || rows[0].hosts != 1 {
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
	if rows[0].hosts != 2 || textOf(rows[0].object, "size") != "480G" {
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
		if want := []int{1, 2, 1}[i]; len(rows) != 1 || rows[0].hosts != want {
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
	if rows := mustSearch(t, s, "SER0199-"+long[:40], matchIs); len(rows) != 1 || rows[0].hosts != 1 {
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
	if len(rows) != 1 || rows[0].hosts != 2 || textOf(rows[0].object, "version") != "3.0.2" {
		t.Errorf("rows = %+v, want 3.0.2 on both hosts and 3.0.1 on none", rows)
	}
}

// textOf is the string a search row's object has under key.
func textOf(object, key string) string {
	var members map[string]any
	if err := json.Unmarshal([]byte(object), &members); err != nil {
		return ""
	}
	s, _ := members[key].(string)
	return s
}

func TestSearchTellsSinceWhenWhatItDoesNotKnowYetHasWaited(t *testing.T) {
	h, s := mustHandler(t)
	before := time.Now().Add(-time.Minute)

	post(h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", openssl301))

	for _, url := range []string{"/api/search?q=openssl", "/api/found?producer=hostfacts&kind=dpkg&object=%7B%7D"} {
		if since := waitingSince(t, h, url); since == nil || since.Before(before) || since.After(time.Now().Add(time.Minute)) {
			t.Errorf("%s: waiting_since = %v, want about now: a record waits", url, since)
		}
	}
	mustMakeSearchable(t, s)
	if since := waitingSince(t, h, "/api/search?q=openssl"); since != nil {
		t.Errorf("waiting_since = %v once nothing waits, want it left out", since)
	}
}

func waitingSince(t *testing.T, h http.Handler, url string) *time.Time {
	t.Helper()
	var answer struct {
		WaitingSince *time.Time `json:"waiting_since"`
	}
	mustDecode(t, get(t, h, url), &answer)
	return answer.WaitingSince
}
