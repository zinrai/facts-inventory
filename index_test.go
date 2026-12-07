package main

import "testing"

// A line that is not JSON is in latest, as no request stores one.
func TestRecordThatCannotBeReadKeepsNoOtherFromBeingFound(t *testing.T) {
	h, s := mustHandler(t)
	post(h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", openssl301)+line(hostB, "dpkg", "2026-12-01T00:00:00Z", openssl301))
	mustExec(t, s.pool, `UPDATE latest SET line = 'not a record' WHERE host_id = (SELECT id FROM hosts WHERE machine_id = $1)`, hostA)

	mustMakeSearchable(t, s)

	if rows := mustSearch(t, s, "openssl", matchIs); len(rows) != 1 || rows[0].Hosts != 1 {
		t.Errorf("rows = %+v, want openssl on the host whose record can be read", rows)
	}
	if n := countRows(t, s, "waiting"); n != 0 {
		t.Errorf("waiting = %d, want none: the record that cannot be read is not tried for ever", n)
	}
}
