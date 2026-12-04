package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecordsAreReturnedAsReceivedForTheKindAsked(t *testing.T) {
	h, _ := mustHandler(t)
	dmi := line(hostA, "dmi", "2026-12-01T00:00:00Z", `{"serial" : "S1"}`)
	mustPost(t, h, dmi+line(hostA, "os", "2026-12-01T00:00:00Z", `{}`)+line(hostB, "os", "2026-12-01T00:00:00Z", `{}`))

	if got := get(t, h, "/api/records?producer=hostfacts&kind=dmi"); got != dmi {
		t.Errorf("records of kind dmi = %q, want the line as sent, %q", got, dmi)
	}
	if got := get(t, h, "/api/records?machine_id="+hostB); strings.Count(got, "\n") != 1 || !strings.Contains(got, hostB) {
		t.Errorf("records of %s = %q, want its one record", hostB, got)
	}
}

func TestEveryRecordOrEveryHostAtOnceIsRefused(t *testing.T) {
	h, _ := mustHandler(t)

	for _, url := range []string{"/api/records", "/api/records?kind=os", "/api/records?producer=hostfacts", "/api/hosts", "/api/hosts?match=prefix"} {
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
		if resp.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400: it names neither a host nor a kind of a producer", url, resp.Code)
		}
	}
}
