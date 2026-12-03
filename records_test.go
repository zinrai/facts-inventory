package main

import (
	"strings"
	"testing"
)

func TestRecordsAreReturnedAsReceivedForTheKindAsked(t *testing.T) {
	h, _ := mustHandler(t)
	dmi := line(hostA, "dmi", "2026-12-01T00:00:00Z", `{"serial" : "S1"}`)
	mustPost(t, h, dmi+line(hostA, "os", "2026-12-01T00:00:00Z", `{}`)+line(hostB, "os", "2026-12-01T00:00:00Z", `{}`))

	if got := get(t, h, "/api/records?kind=dmi"); got != dmi {
		t.Errorf("records of kind dmi = %q, want the line as sent, %q", got, dmi)
	}
	if got := get(t, h, "/api/records?machine_id="+hostB); strings.Count(got, "\n") != 1 || !strings.Contains(got, hostB) {
		t.Errorf("records of %s = %q, want its one record", hostB, got)
	}
	if got := get(t, h, "/api/records"); strings.Count(got, "\n") != 3 {
		t.Errorf("records = %q, want all three", got)
	}
}
