package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	factsrecord "github.com/zinrai/facts-record"
)

func TestNewerRecordReplacesTheLatest(t *testing.T) {
	h, s := mustHandler(t)

	mustPost(t, h, line(hostA, "dmi", "2026-12-01T00:00:00Z", `{"serial":"S1"}`))
	mustPost(t, h, line(hostA, "dmi", "2026-12-02T00:00:00Z", `{"serial":"S2"}`))

	if got := latestLines(t, s, hostA); len(got) != 1 || !strings.Contains(got[0], "S2") {
		t.Errorf("latest = %q, want the record of 12-02 alone", got)
	}
}

func TestOlderRecordDoesNotReplaceNewer(t *testing.T) {
	h, s := mustHandler(t)

	mustPost(t, h, line(hostA, "dmi", "2026-12-02T00:00:00Z", `{"serial":"new"}`))
	first := receivedAt(t, s, hostA)
	mustPost(t, h, line(hostA, "dmi", "2026-12-01T00:00:00Z", `{"serial":"old"}`))

	if got := latestLines(t, s, hostA); len(got) != 1 || !strings.Contains(got[0], "new") {
		t.Errorf("latest = %q, want the newer record alone", got)
	}
	if again := receivedAt(t, s, hostA); !again.Equal(first) {
		t.Errorf("received_at of the newer record = %v after the older arrived, want %v as before: it did not arrive again", again, first)
	}
}

func TestResentRecordIsNotedAsArrived(t *testing.T) {
	h, s := mustHandler(t)
	file := line(hostA, "dmi", "2026-12-01T00:00:00Z", `{}`)
	mustPost(t, h, file)
	first := receivedAt(t, s, hostA)

	mustPost(t, h, file)

	if again := receivedAt(t, s, hostA); !again.After(first) {
		t.Errorf("received_at = %v after the resend, want later than %v", again, first)
	}
}

func TestFileWithTwoRecordsOfOneKindForAHostIsRefused(t *testing.T) {
	h, s := mustHandler(t)
	file := line(hostA, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"a"}]}`) +
		line(hostB, "dpkg", "2026-12-01T00:00:00Z", `{"packages":[{"name":"a"}]}`) +
		line(hostA, "dpkg", "2026-12-02T00:00:00Z", `{"packages":[{"name":"b"}]}`)

	resp := post(h, file)

	if resp.Code != http.StatusUnprocessableEntity || !strings.Contains(resp.Body.String(), "line 3") {
		t.Errorf("response = %d %q, want 422 naming line 3", resp.Code, resp.Body.String())
	}
	if got := latestLines(t, s, hostA); len(got) != 0 {
		t.Errorf("latest = %q, want nothing stored", got)
	}
}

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

func TestLineThatIsNotOneRecordAsJSONTextIsRefused(t *testing.T) {
	h, s := mustHandler(t)
	good := strings.TrimSuffix(line(hostA, "os", "2026-12-01T00:00:00Z", `{}`), "\n")
	for name, file := range map[string]string{
		"a name twice in the data":   line(hostA, "os", "2026-12-01T00:00:00Z", `{"things":[{"name":"a","name":"b"}]}`),
		"a name twice in the record": strings.Replace(good, `{"kind"`, `{"kind":"dmi","kind"`, 1) + "\n",
		"data that is no object":     line(hostA, "os", "2026-12-01T00:00:00Z", `["a"]`),
		"something after the record": good + ` {}` + "\n",
		"no object":                  `["a"]` + "\n",
	} {
		if resp := post(h, file); resp.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: response = %d %q, want 422", name, resp.Code, resp.Body.String())
		}
	}
	if got := latestLines(t, s, hostA); len(got) != 0 {
		t.Errorf("latest = %q, want nothing stored", got)
	}
}

// A producer that follows a later version of the record form prints a
// property this facts-inventory does not know; its hosts must not grow
// stale for it, and what reads their records gets them whole.
func TestRecordWithAPropertyTheFormDoesNotHaveIsKeptAsSent(t *testing.T) {
	h, _ := mustHandler(t)
	sent := `{"kind":"dpkg","kind_version":1,"host":"node01","machine_id":"` + hostA + `","generated_at":"2026-12-01T00:00:00Z","producer":"hostfacts-dpkg","producer_version":"9.9.9","data":{"packages":[]},"site":"tokyo"}` + "\n"

	mustPost(t, h, sent)

	if got := get(t, h, "/api/records?machine_id="+hostA); got != sent {
		t.Errorf("record = %q, want it as sent, %q", got, sent)
	}
}

// Raising the facts-record go.mod requires changes the contract checked
// here only with this file, which the specification names too.
func TestRecordSchemaIsThatOfTheFactsRecordRequired(t *testing.T) {
	if !bytes.Equal(recordSchemaJSON, factsrecord.Schema) {
		t.Error(`record.schema.json is not that of the facts-record go.mod requires; replace it:
cp "$(go list -m -f '{{.Dir}}' github.com/zinrai/facts-record)/record.schema.json" .`)
	}
}

// readRecord gives the schema an empty object for the data.
func TestTheSchemaSaysOfDataOnlyThatItIsAnObject(t *testing.T) {
	var schema struct {
		Properties struct {
			Data map[string]any `json:"data"`
		} `json:"properties"`
	}
	mustDecode(t, string(recordSchemaJSON), &schema)

	data := schema.Properties.Data
	if _, described := data["description"]; data["type"] != "object" || len(data) != 2 || !described {
		t.Errorf("data in record.schema.json = %v, want a type of object and a description alone: what else it says of data is not checked", data)
	}
}

func TestRecordIsGivenOutAtOnceAndFoundOnceItWasMadeSearchable(t *testing.T) {
	h, s := mustHandler(t)

	post(h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", openssl301))

	if records := get(t, h, "/api/records?machine_id="+hostA); !strings.Contains(records, "3.0.1") {
		t.Errorf("records of the host = %q, want the record it just sent", records)
	}
	if rows := mustSearch(t, s, "openssl", matchIs); len(rows) != 0 {
		t.Errorf("rows before the record was made searchable = %+v, want none: a request does not wait for the search", rows)
	}
	mustMakeSearchable(t, s)
	if rows := mustSearch(t, s, "openssl", matchIs); len(rows) != 1 || rows[0].hosts != 1 {
		t.Errorf("rows after = %+v, want openssl on the host", rows)
	}
}

func TestRecordWhoseDataDidNotChangeDoesNotWait(t *testing.T) {
	h, s := mustHandler(t)
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", openssl301))

	post(h, line(hostA, "dpkg", "2026-12-02T00:00:00Z", openssl301))

	if n := countRows(t, s, "waiting"); n != 0 {
		t.Errorf("waiting = %d, want none: hosts send unchanged facts every day", n)
	}
}
