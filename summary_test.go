package main

import (
	"context"
	"strings"
	"testing"
)

func TestResendShowsInWhenTheHostLastSent(t *testing.T) {
	h, s := mustHandler(t)
	old := line(hostA, "dmi", "2026-12-01T00:00:00Z", `{}`)
	mustPost(t, h, old)
	mustPost(t, h, strings.Replace(line(hostA, "dpkg", "2026-12-02T00:00:00Z", `{}`), `"producer":"hostfacts"`, `"producer":"hostfacts-dpkg"`, 1))
	first := mustHosts(t, s, hostsAsked{name: "node01", match: matchIs})[0]

	mustPost(t, h, old)

	again := mustHosts(t, s, hostsAsked{name: "node01", match: matchIs})[0]
	if !again.LastReceivedAt.After(first.LastReceivedAt) || !again.OldestRecord.ReceivedAt.After(first.OldestRecord.ReceivedAt) {
		t.Errorf("host after its older record was sent again = %+v, want received later than in %+v", again, first)
	}
	if !first.LastReceivedAt.After(first.OldestRecord.ReceivedAt) {
		t.Errorf("host = %+v, want last received when its newer record arrived, after its older one", first)
	}
	if again.OldestRecord.Producer != "hostfacts" || again.OldestRecord.Kind != "dmi" {
		t.Errorf("oldest record = %+v, want the dmi of hostfacts", again.OldestRecord)
	}
}

// The second request about a host waits for the first from its start,
// before the first has stored anything: what it stores and counts is then
// on top of what the first did.
func TestHostIsKnownByTheNameInItsNewestRecord(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`))

	mustPost(t, h, strings.Replace(line(hostA, "dmi", "2026-12-02T00:00:00Z", `{}`), "node01", "renamed01", 1))

	if hosts := mustHosts(t, s, hostsAsked{name: "renamed01", match: matchIs}); len(hosts) != 1 {
		t.Errorf("hosts named renamed01 = %+v, want the host by the name its newest record has", hosts)
	}
}

func TestRecordsOfAHostArrivingTogetherAreAllSummarized(t *testing.T) {
	h, s := mustHandler(t)
	ctx := context.Background()
	mustPost(t, h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`))
	dmi, err := parseRecords([]byte(line(hostA, "dmi", "2026-12-01T00:00:00Z", `{}`)))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	if _, err := lockHosts(ctx, first, dmi); err != nil {
		t.Fatal(err)
	}

	second := make(chan int, 1)
	go func() { second <- post(h, line(hostA, "cpu", "2026-12-01T00:00:00Z", `{}`)).Code }()
	mustWaitForLock(t, s)
	if _, err := addRecords(ctx, first, dmi); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if code := <-second; code != 200 {
		t.Fatalf("the request that arrived second = %d, want 200", code)
	}
	if hosts := mustHosts(t, s, hostsAsked{name: "node01", match: matchIs}); len(hosts) != 1 || hosts[0].Records != 3 {
		t.Errorf("hosts = %+v, want the host with the records of all three requests", hosts)
	}
}
