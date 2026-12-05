package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// scanRequests are one of each kind of request that is a scan, for
// hosts that have openssl.
func scanRequests(t *testing.T, s *store) []string {
	t.Helper()
	return []string{
		"/api/records?producer=hostfacts&kind=dpkg",
		"/api/hosts?host=nod&match=prefix",
		"/api/hosts?oldest_before=2026-12-02T00:00:00Z",
		"/api/search?q=open&match=prefix",
		mustSearch(t, s, "openssl", matchIs)[0].FoundURL(),
	}
}

func TestScanBeyondThoseServedAtOnceIsRefusedWhileARequestByAKeyIsAnswered(t *testing.T) {
	h, s, scans := mustHandlerOfScans(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl"}]}`))
	requests := scanRequests(t, s)
	mustTakeEveryPlace(t, scans)

	for _, url := range requests {
		if code := status(h, url); code != http.StatusServiceUnavailable {
			t.Errorf("%s = %d while every place is taken, want 503", url, code)
		}
	}
	for _, url := range []string{"/api/hosts/" + hostA, "/api/records?machine_id=" + hostA, "/api/hosts?host=node01", "/api/search?q=openssl"} {
		if code := status(h, url); code != http.StatusOK {
			t.Errorf("%s = %d while every place for a scan is taken, want 200", url, code)
		}
	}
	mustPost(t, h, line(hostB, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl"}]}`))
}

func TestScanThatWasAnsweredLeavesItsPlace(t *testing.T) {
	h, s, scans := mustHandlerOfScans(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl"}]}`))

	for _, url := range scanRequests(t, s) {
		for range cap(scans) + 1 {
			get(t, h, url)
		}
	}
}

// mustTakeEveryPlace leaves no place for a scan until the test ends, as
// requests still being served would.
func mustTakeEveryPlace(t *testing.T, scans scans) {
	t.Helper()
	for range cap(scans) {
		if !scans.enter(true) {
			t.Fatal("a place for a scan was taken before the test took it")
		}
	}
}

func TestScansThatWouldLeaveNoConnectionForOtherRequestsAreRefused(t *testing.T) {
	for _, n := range []int{0, 4, 5} {
		if _, err := newScans(n, 4); err == nil {
			t.Errorf("%d scans at once over 4 connections were taken", n)
		}
	}
	if _, err := newScans(3, 4); err != nil {
		t.Errorf("3 scans at once over 4 connections: %v", err)
	}
}

func status(h http.Handler, url string) int {
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
	return resp.Code
}
