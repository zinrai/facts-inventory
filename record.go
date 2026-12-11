package main

import (
	"bytes"
	_ "embed"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// record.schema.json is the contract of facts-record, the form every
// producer prints. A copy in this tree, not read from the module alone:
// openapi.yaml names it for a line of records, and whatever reads the
// specification finds it beside it. A test holds the copy to the
// facts-record go.mod requires.
//
//go:embed record.schema.json
var recordSchemaJSON []byte

const recordSchemaURL = "https://github.com/zinrai/facts-inventory/blob/main/record.schema.json"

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
	// Named by where this tree publishes it, not by a file name: a name
	// without a scheme is resolved against the working directory, and that
	// path would appear in every error sent to a host.
	if err := c.AddResource(recordSchemaURL, doc); err != nil {
		panic(err)
	}
	return c.MustCompile(recordSchemaURL)
}

type record struct {
	Kind      string
	Host      string
	MachineID string
	Producer  string
	// Data is the data as it was sent.
	Data []byte
	// At is generated_at as a time, which orders the records of a host.
	At time.Time
	// line is the record as received; it is what is stored, never a
	// re-encoding.
	line []byte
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
	// two days' files together is told, and no record is compared with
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
	instance, data, err := readRecord(line)
	if err != nil {
		return record{}, err
	}
	if err := recordSchema.Validate(instance); err != nil {
		return record{}, err
	}
	// Strings, and a time: the schema held them to it.
	r := record{Data: data, line: bytes.Clone(line)}
	r.Kind, r.Host = instance["kind"].(string), instance["host"].(string)
	r.MachineID, r.Producer = instance["machine_id"].(string), instance["producer"].(string)
	r.At, err = time.Parse(time.RFC3339, instance["generated_at"].(string))
	return r, err
}

// readRecord reads a line as what the schema checks, and its data as it
// was sent. The data is not read into what the schema checks: of data
// record.schema.json says only that it is an object, which is checked
// here, and reading every package of a host into maps to be told so took
// a third of the time of this process. An empty object stands for it.
//
// By jsontext as it comes, here and wherever a record is read again:
// names twice in one object and strings that are not UTF-8 are refused,
// so that what is stored is what makeSearchable can read.
func readRecord(line []byte) (map[string]any, []byte, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(line))
	if dec.PeekKind() != '{' {
		return nil, nil, errors.New("a record is a JSON object")
	}
	dec.ReadToken()
	instance := map[string]any{}
	var data []byte
	for dec.PeekKind() == '"' {
		name, value, err := readMember(dec)
		if err != nil {
			return nil, nil, err
		}
		if name == "data" && value.Kind() == '{' {
			instance[name], data = map[string]any{}, bytes.Clone(value)
			continue
		}
		if instance[name], err = jsonschema.UnmarshalJSON(bytes.NewReader(value)); err != nil {
			return nil, nil, err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, nil, errors.New("a line holds one record, and nothing after it")
	}
	return instance, data, nil
}

func readMember(dec *jsontext.Decoder) (string, jsontext.Value, error) {
	name, err := dec.ReadToken()
	if err != nil {
		return "", nil, err
	}
	// Taken before the value is read: the token is only good until the
	// next is.
	key := name.String()
	value, err := dec.ReadValue()
	return key, value, err
}
