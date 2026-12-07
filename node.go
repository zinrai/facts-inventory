package main

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"slices"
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
	return decodeNode(jsontext.NewDecoder(bytes.NewReader(b)))
}

func decodeNode(dec *jsontext.Decoder) (node, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return node{}, err
	}
	switch tok.Kind() {
	case '{':
		return decodeObject(dec)
	case '[':
		return decodeArray(dec)
	case '"':
		return node{kind: scalarNode, scalar: tok.String(), isText: true}, nil
	case '0', 't', 'f', 'n':
		// A number as it was written: 1.0 is not made 1.
		return node{kind: scalarNode, scalar: tok.String()}, nil
	}
	return node{}, errors.New("unexpected JSON token")
}

func decodeObject(dec *jsontext.Decoder) (node, error) {
	n := node{kind: objectNode}
	for dec.PeekKind() == '"' {
		name, err := dec.ReadToken()
		if err != nil {
			return node{}, err
		}
		// Taken before the value is read: the token is only good until
		// the next is.
		key := name.String()
		v, err := decodeNode(dec)
		if err != nil {
			return node{}, err
		}
		n.members = append(n.members, member{Key: key, Value: v})
	}
	_, err := dec.ReadToken()
	return n, err
}

func decodeArray(dec *jsontext.Decoder) (node, error) {
	n := node{kind: arrayNode}
	for kind := dec.PeekKind(); kind != ']' && kind != 0; kind = dec.PeekKind() {
		v, err := decodeNode(dec)
		if err != nil {
			return node{}, err
		}
		n.items = append(n.items, v)
	}
	_, err := dec.ReadToken()
	return n, err
}

func (n node) IsObject() bool { return n.kind == objectNode }

// JSON keeps the producer's order of members, which jsonb would not.
func (n node) JSON() string {
	return string(n.appendJSON(nil))
}

func (n node) appendJSON(b []byte) []byte {
	switch n.kind {
	case scalarNode:
		return n.appendScalar(b)
	case objectNode:
		return n.appendObject(b)
	case arrayNode:
		return n.appendArray(b)
	}
	return b
}

func (n node) appendScalar(b []byte) []byte {
	if n.isText {
		return appendQuoted(b, n.scalar)
	}
	return append(b, n.scalar...)
}

func (n node) appendObject(b []byte) []byte {
	b = append(b, '{')
	for i, m := range n.members {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendQuoted(b, m.Key)
		b = append(b, ':')
		b = m.Value.appendJSON(b)
	}
	return append(b, '}')
}

func (n node) appendArray(b []byte) []byte {
	b = append(b, '[')
	for i, item := range n.items {
		if i > 0 {
			b = append(b, ',')
		}
		b = item.appendJSON(b)
	}
	return append(b, ']')
}

// appendQuoted writes a string with no more escaped than JSON needs:
// "R&D" is stored as the producer wrote it. The error is of a string
// that is not UTF-8, which is written with what is not replaced.
func appendQuoted(b []byte, s string) []byte {
	b, _ = jsontext.AppendQuote(b, s)
	return b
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

// hasText tells whether the object has a string of its own, or a list
// with one: what a search finds an object by.
func (n node) hasText() bool {
	for _, m := range n.members {
		if m.Value.isText || slices.ContainsFunc(m.Value.items, func(item node) bool { return item.isText }) {
			return true
		}
	}
	return false
}
