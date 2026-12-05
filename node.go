package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// node is a JSON value with its object members in the order the producer
// wrote them. encoding/json's maps and PostgreSQL's jsonb both reorder keys,
// and a disk listed with its serial before its model reads as noise.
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

func (n node) IsObject() bool { return n.kind == objectNode }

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
	// No HTML escaping: "R&D" is stored as the producer wrote it.
	enc.SetEscapeHTML(false)
	enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

func (n node) sortedMembers() []member {
	return slices.SortedFunc(slices.Values(n.members), func(a, b member) int { return cmp.Compare(a.Key, b.Key) })
}

func (n node) keys() []string {
	var keys []string
	for _, m := range n.members {
		keys = append(keys, m.Key)
	}
	return keys
}

// texts are the string values of an object, a list's items included: what
// a search finds it by.
func (n node) texts() []string {
	var texts []string
	for _, m := range n.members {
		texts = append(texts, m.Value.strings()...)
	}
	return texts
}

func (n node) strings() []string {
	if n.kind == scalarNode && n.isText {
		return []string{n.scalar}
	}
	var texts []string
	for _, item := range n.items {
		if item.kind == scalarNode && item.isText {
			texts = append(texts, item.scalar)
		}
	}
	return texts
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
