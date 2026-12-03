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
