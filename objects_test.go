package main

import (
	"testing"
)

func TestRecordThatIsOnlyWrittenAnotherWayChangesNothingOfTheSearch(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", openssl301)+line(hostB, "dpkg", "2026-12-01T00:00:00Z", openssl301))

	mustPost(t, h, line(hostB, "dpkg", "2026-12-02T00:00:00Z", `{ "packages": [ {"version": "3.0.1", "name": "openssl"} ] }`))

	rows := mustSearch(t, s, "openssl", matchIs)
	if len(rows) != 1 || rows[0].Hosts != 2 {
		t.Fatalf("rows = %+v, want openssl once on both hosts: the order and spacing it is written in make no other object", rows)
	}
	if hosts := mustFound(t, h, rows[0]); len(hosts) != 2 {
		t.Errorf("hosts = %+v, want both", hosts)
	}
	if objects, links := countRows(t, s, "objects"), countRows(t, s, "host_objects"); objects != 1 || links != 2 {
		t.Errorf("objects = %d, links = %d; want 1 and 2", objects, links)
	}
}

func TestValueNoSearchCanAskForIsLeftOutAndTheRestOfItsObjectIsFound(t *testing.T) {
	h, s := mustHandler(t)

	mustPost(t, h, line(hostA, "x", "2026-12-01T00:00:00Z", `{"things":[{"name":"odd","note":"a\u0000b"}]}`))

	if rows := mustSearch(t, s, "odd", matchIs); len(rows) != 1 || rows[0].Object.Get("note").Text() != "a\x00b" {
		t.Errorf("rows for the name beside them = %+v, want its object, whole", rows)
	}
	if objects, values := countRows(t, s, "objects"), countRows(t, s, "object_values"); objects != 1 || values != 1 {
		t.Errorf("objects = %d, values = %d; want 1 and 1: the note is found by nothing", objects, values)
	}
}
