package main

import (
	"context"
	"testing"
)

func TestResendShowsInWhenTheHostLastSent(t *testing.T) {
	h, s := mustHandler(t)
	file := line(hostA, "dmi", "2026-12-01T00:00:00Z", `{}`)
	mustPost(t, h, file)
	first := mustHosts(t, s, hostsAsked{name: "node01", match: matchIs})[0]

	mustPost(t, h, file)

	again := mustHosts(t, s, hostsAsked{name: "node01", match: matchIs})[0]
	if !again.LastReceivedAt.After(first.LastReceivedAt) || !again.OldestRecord.ReceivedAt.After(first.OldestRecord.ReceivedAt) {
		t.Errorf("host after the resend = %+v, want received later than in %+v", again, first)
	}
}

func TestRecordsOfAHostArrivingTogetherAreAllSummarized(t *testing.T) {
	h, s := mustHandler(t)
	ctx := context.Background()
	dmi, err := parseRecords([]byte(line(hostA, "dmi", "2026-12-01T00:00:00Z", `{}`)))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	if _, err := addRecords(ctx, first, dmi); err != nil {
		t.Fatal(err)
	}

	second := make(chan int, 1)
	go func() { second <- post(h, line(hostA, "os", "2026-12-01T00:00:00Z", `{}`)).Code }()
	mustWaitForLock(t, s, "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted")
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if code := <-second; code != 200 {
		t.Fatalf("the request that arrived second = %d, want 200", code)
	}
	if hosts := mustHosts(t, s, hostsAsked{name: "node01", match: matchIs}); len(hosts) != 1 || hosts[0].Records != 2 {
		t.Errorf("hosts = %+v, want the host with the records of both requests", hosts)
	}
}

func TestHostsStoredBeforeTheirSummaryAreSummarizedOnStart(t *testing.T) {
	config := mustSchema(t)
	s := mustOpen(t, config)
	mustPost(t, newHandler(s), line(hostA, "os", "2026-12-01T00:00:00Z", `{}`)+line(hostB, "os", "2026-12-01T00:00:00Z", `{}`))
	mustExec(t, s, "DELETE FROM hosts")

	restarted := mustOpen(t, config)

	if hosts := mustHosts(t, restarted, hostsAsked{name: "node01", match: matchIs}); len(hosts) != 2 {
		t.Errorf("hosts after the start = %+v, want both hosts that have records", hosts)
	}
}
