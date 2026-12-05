package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// record.schema.json is a verbatim copy of hostfacts', the form every
// producer prints.
//
//go:embed record.schema.json
var recordSchemaJSON []byte

const recordSchemaURL = "https://github.com/zinrai/hostfacts/blob/main/record.schema.json"

var recordSchema = compileRecordSchema()

func compileRecordSchema() *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(recordSchemaJSON))
	if err != nil {
		panic(err)
	}
	c := jsonschema.NewCompiler()
	// Formats asserted, not only annotated: generated_at orders the records
	// of a host, and one that is not a time could not be ordered.
	c.AssertFormat()
	// Named by where hostfacts publishes it, not by a file name: a name
	// without a scheme is resolved against the working directory, and that
	// path would appear in every error sent to a host.
	if err := c.AddResource(recordSchemaURL, doc); err != nil {
		panic(err)
	}
	return c.MustCompile(recordSchemaURL)
}

type record struct {
	Kind            string `json:"kind"`
	KindVersion     int    `json:"kind_version"`
	Host            string `json:"host"`
	MachineID       string `json:"machine_id"`
	GeneratedAt     string `json:"generated_at"`
	Producer        string `json:"producer"`
	ProducerVersion string `json:"producer_version"`
	// PerHost names the properties in Data whose values every host has of
	// its own: its producer says so, and nothing here knows the kind.
	PerHost []string        `json:"per_host"`
	Data    json.RawMessage `json:"data"`

	// At is generated_at as a time, which orders the records of a host.
	At time.Time `json:"-"`
	// line is the record as received; it is what is stored, never a
	// re-encoding.
	line []byte
}

// perHost is what the record names per host, each once and in one order,
// never null: two producers' versions that list the names in another
// order mean the same.
func (r record) perHost() []string {
	return orEmpty(slices.Compact(slices.Sorted(slices.Values(r.PerHost))))
}

// parseRecords checks every line before returning any: a file with one bad
// line is rejected whole, so that a host is never stored half updated.
func parseRecords(body []byte) ([]record, error) {
	body = bytes.TrimSuffix(body, []byte("\n"))
	if len(body) == 0 {
		return nil, errors.New("no record")
	}
	var records []record
	// A file holds one record of a kind of a producer for a host. A
	// second is refused, not taken for the newer of the two: whoever put
	// two days' files together is told, and no record is indexed against
	// another of the same request.
	lineOf := map[[3]string]int{}
	for i, line := range bytes.Split(body, []byte("\n")) {
		r, err := parseRecord(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		of := [3]string{r.MachineID, r.Producer, r.Kind}
		if first := lineOf[of]; first > 0 {
			return nil, fmt.Errorf("line %d: a second record of kind %s of %s for the host of line %d; a file holds one", i+1, r.Kind, r.Producer, first)
		}
		lineOf[of] = i + 1
		records = append(records, r)
	}
	return records, nil
}

func parseRecord(line []byte) (record, error) {
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
	if err != nil {
		return record{}, err
	}
	if err := recordSchema.Validate(instance); err != nil {
		return record{}, err
	}
	var r record
	if err := json.Unmarshal(line, &r); err != nil {
		return record{}, err
	}
	r.At, err = time.Parse(time.RFC3339, r.GeneratedAt)
	if err != nil {
		return record{}, err
	}
	r.line = bytes.Clone(line)
	return r, nil
}
