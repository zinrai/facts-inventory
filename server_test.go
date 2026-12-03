package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	hostA = "0123456789abcdef0123456789abcdef"
	hostB = "fedcba9876543210fedcba9876543210"
)

func TestFileWithAnInvalidLineStoresNothing(t *testing.T) {
	h, s := mustHandler(t)
	file := line(hostA, "os", "2026-12-01T00:00:00Z", `{}`) +
		line("not-a-machine-id", "dmi", "2026-12-01T00:00:00Z", `{}`)

	resp := post(h, file)

	if resp.Code != http.StatusUnprocessableEntity || !strings.Contains(resp.Body.String(), "line 2") {
		t.Errorf("response = %d %q, want 422 naming line 2", resp.Code, resp.Body.String())
	}
	if got := latestLines(t, s, hostA); len(got) != 0 {
		t.Errorf("latest = %q, want nothing stored", got)
	}
}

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

func get(t *testing.T, h http.Handler, url string) string {
	t.Helper()
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %q, want 200", url, resp.Code, resp.Body.String())
	}
	return resp.Body.String()
}

func line(machineID, kind, generatedAt, data string) string {
	return fmt.Sprintf(`{"kind":%q,"kind_version":1,"host":"node01","machine_id":%q,"generated_at":%q,"producer":"hostfacts","producer_version":"0.1.0","data":%s}`+"\n",
		kind, machineID, generatedAt, data)
}

func post(h http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/records", strings.NewReader(body))
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	return resp
}

func mustPost(t *testing.T, h http.Handler, body string) {
	t.Helper()
	if resp := post(h, body); resp.Code != http.StatusOK {
		t.Fatalf("response = %d %q, want 200", resp.Code, resp.Body.String())
	}
}

func TestAnOrderThatIsNotKnownIsRefused(t *testing.T) {
	h, _ := mustHandler(t)

	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/hosts?order=size", nil))

	if resp.Code != http.StatusBadRequest {
		t.Errorf("GET /api/hosts?order=size = %d, want 400: an order is not a column to sort by", resp.Code)
	}
}

func TestAMatchThatIsNotKnownIsRefused(t *testing.T) {
	h, _ := mustHandler(t)

	for _, url := range []string{"/api/search?q=openssl&match=suffix", "/api/hosts?host=node&match=suffix"} {
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
		if resp.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400: it must not be answered as another match", url, resp.Code)
		}
	}
}

func TestAPartOfAValueTooShortToNarrowTheSearchIsRefused(t *testing.T) {
	h, _ := mustHandler(t)
	mustPost(t, h, line(hostA, "net", "2026-12-01T00:00:00Z", `{"interfaces":[{"name":"lo"}]}`))

	for url, want := range map[string]int{
		"/api/search?q=lo&match=contains": http.StatusBadRequest,
		"/api/search?q=lo&match=prefix":   http.StatusBadRequest,
		"/api/search?q=lo":                http.StatusOK,
		"/api/search?q=lo0&match=prefix":  http.StatusOK,
	} {
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
		if resp.Code != want {
			t.Errorf("GET %s = %d, want %d: a whole value may be short, a part of one not", url, resp.Code, want)
		}
	}
}
