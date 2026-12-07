package main

import (
	"net/http"
	"strings"
	"testing"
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
