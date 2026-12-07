package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// scanRequests are one of each kind of request that is a scan, for
// hosts that have openssl: one more host has libc6 than the row of a
// request by a key has, and as many have zlib1g as such a row has.
func scanRequests(t *testing.T, h described, s *store) []string {
	t.Helper()
	var many strings.Builder
	for n := range fewHosts {
		many.WriteString(lineOf(n, "dpkg", `{"packages":[{"name":"libc6"},{"name":"zlib1g"}]}`))
	}
	many.WriteString(lineOf(fewHosts, "dpkg", `{"packages":[{"name":"libc6"}]}`))
	mustPost(t, h, many.String())
	return []string{
		"/api/records?producer=hostfacts&kind=dpkg",
		"/api/hosts?host=nod&match=prefix",
		"/api/hosts?oldest_before=2026-12-02T00:00:00Z",
		"/api/hosts?received_before=2026-12-02T00:00:00Z",
		"/api/search?q=open&match=prefix",
		mustSearch(t, s, "libc6", matchIs)[0].FoundURL(),
	}
}

func TestScanBeyondThoseServedAtOnceIsRefusedWhileARequestByAKeyIsAnswered(t *testing.T) {
	h, s, scans := mustHandlerOfScans(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl"}]}`))
	requests := scanRequests(t, h, s)
	oneHost, fewHosts := mustSearch(t, s, "openssl", matchIs)[0].FoundURL(), mustSearch(t, s, "zlib1g", matchIs)[0].FoundURL()
	mustTakeEveryPlace(t, scans)

	for _, url := range requests {
		if code := status(h, url); code != http.StatusServiceUnavailable {
			t.Errorf("%s = %d while every place is taken, want 503", url, code)
		}
	}
	for _, url := range []string{"/api/hosts/" + hostA, "/api/records?machine_id=" + hostA, "/api/hosts?host=node01", "/api/search?q=openssl", oneHost, fewHosts} {
		if code := status(h, url); code != http.StatusOK {
			t.Errorf("%s = %d while every place for a scan is taken, want 200", url, code)
		}
	}
	mustPost(t, h, line(hostB, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl"}]}`))
}

func TestScanThatWasAnsweredLeavesItsPlace(t *testing.T) {
	h, s, scans := mustHandlerOfScans(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"openssl"}]}`))

	for _, url := range scanRequests(t, h, s) {
		getTimes(t, h, url, cap(scans)+1)
	}
}

func getTimes(t *testing.T, h http.Handler, url string, n int) {
	t.Helper()
	for range n {
		get(t, h, url)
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
	for _, n := range []int{0, 3, 4, 5} {
		if _, err := newScans(n, 4); err == nil {
			t.Errorf("%d scans at once over 4 connections were taken: one makes the records searchable, and one must stay", n)
		}
	}
	if _, err := newScans(2, 4); err != nil {
		t.Errorf("2 scans at once over 4 connections: %v", err)
	}
}

func status(h http.Handler, url string) int {
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
	return resp.Code
}
