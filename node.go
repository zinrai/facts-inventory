package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// node is a JSON value with its object members in the order the producer
// wrote them. encoding/json's maps and PostgreSQL's jsonb both reorder keys,
// and a page that lists a disk's serial before its model reads as noise.
type node struct {
	kind    nodeKind
	members []member
	items   []node
	scalar  string
	isText  bool
}

type nodeKind int

const (
	missingNode nodeKind = iota
	scalarNode
	objectNode
	arrayNode
)

type member struct {
	Key   string
	Value node
}

func parseNode(b []byte) (node, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return decodeNode(dec)
}

func decodeNode(dec *json.Decoder) (node, error) {
	tok, err := dec.Token()
	if err != nil {
		return node{}, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '{' {
			return decodeObject(dec)
		}
		return decodeArray(dec)
	case string:
		return node{kind: scalarNode, scalar: t, isText: true}, nil
	case json.Number:
		return node{kind: scalarNode, scalar: t.String()}, nil
	case bool:
		return node{kind: scalarNode, scalar: strconv.FormatBool(t)}, nil
	case nil:
		return node{kind: scalarNode, scalar: "null"}, nil
	}
	return node{}, errors.New("unexpected JSON token")
}

func decodeObject(dec *json.Decoder) (node, error) {
	n := node{kind: objectNode}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return node{}, err
		}
		v, err := decodeNode(dec)
		if err != nil {
			return node{}, err
		}
		n.members = append(n.members, member{Key: tok.(string), Value: v})
	}
	_, err := dec.Token()
	return n, err
}

func decodeArray(dec *json.Decoder) (node, error) {
	n := node{kind: arrayNode}
	for dec.More() {
		v, err := decodeNode(dec)
		if err != nil {
			return node{}, err
		}
		n.items = append(n.items, v)
	}
	_, err := dec.Token()
	return n, err
}

// The methods below are what the page templates see.

func (n node) IsScalar() bool { return n.kind == scalarNode }
func (n node) IsObject() bool { return n.kind == objectNode }
func (n node) IsArray() bool  { return n.kind == arrayNode }
func (n node) IsMissing() bool {
	return n.kind == missingNode
}
func (n node) Text() string      { return n.scalar }
func (n node) Members() []member { return n.members }
func (n node) Items() []node     { return n.items }

// IsTable tells whether the value is a list of objects, shown as a table
// with one row per object.
func (n node) IsTable() bool {
	if n.kind != arrayNode || len(n.items) == 0 {
		return false
	}
	for _, item := range n.items {
		if item.kind != objectNode {
			return false
		}
	}
	return true
}

// Columns returns the keys of a list of objects in the order they first
// appear: objects of one list may not all have the same keys.
func (n node) Columns() []string {
	return columnsOf(n.items)
}

func columnsOf(objects []node) []string {
	var keys []string
	for _, o := range objects {
		keys = appendMissing(keys, o.keys())
	}
	return keys
}

func (n node) keys() []string {
	var keys []string
	for _, m := range n.members {
		keys = append(keys, m.Key)
	}
	return keys
}

// appendMissing appends the items of more that list lacks, keeping the
// order they first appear in.
func appendMissing(list, more []string) []string {
	for _, item := range more {
		if !slices.Contains(list, item) {
			list = append(list, item)
		}
	}
	return list
}

func (n node) Get(key string) node {
	for _, m := range n.members {
		if m.Key == key {
			return m.Value
		}
	}
	return node{}
}

// JSON keeps the producer's order of members, which jsonb would not.
func (n node) JSON() string {
	var b strings.Builder
	n.writeJSON(&b)
	return b.String()
}

func (n node) writeJSON(b *strings.Builder) {
	switch n.kind {
	case scalarNode:
		if n.isText {
			b.WriteString(quoteJSON(n.scalar))
			return
		}
		b.WriteString(n.scalar)
	case objectNode:
		n.writeObject(b)
	case arrayNode:
		n.writeArray(b)
	}
}

func (n node) writeObject(b *strings.Builder) {
	b.WriteByte('{')
	for i, m := range n.members {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(quoteJSON(m.Key))
		b.WriteByte(':')
		m.Value.writeJSON(b)
	}
	b.WriteByte('}')
}

func (n node) writeArray(b *strings.Builder) {
	b.WriteByte('[')
	for i, item := range n.items {
		if i > 0 {
			b.WriteByte(',')
		}
		item.writeJSON(b)
	}
	b.WriteByte(']')
}

func quoteJSON(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// No HTML escaping: "R&D" stays as the producer wrote it.
	enc.SetEscapeHTML(false)
	enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

// searchableObjects returns, once each, the objects in n that have at least
// one value of their own: a package, a disk, a BIOS. An object that only
// holds other objects or lists, such as the whole data of dpkg, is left
// out: it would be as large as the record and match whatever it contains.
func searchableObjects(n node) []string {
	var found []string
	seen := map[string]bool{}
	n.walk(func(o node) {
		if !o.hasScalar() {
			return
		}
		text := o.JSON()
		if !seen[text] {
			seen[text] = true
			found = append(found, text)
		}
	})
	return found
}

func (n node) walk(f func(node)) {
	if n.kind == objectNode {
		f(n)
	}
	for _, m := range n.members {
		m.Value.walk(f)
	}
	for _, item := range n.items {
		item.walk(f)
	}
}

func (n node) hasScalar() bool {
	for _, m := range n.members {
		if m.Value.kind == scalarNode {
			return true
		}
	}
	return false
}
