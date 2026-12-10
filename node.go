package main

import (
	"bytes"
	"cmp"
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
	key   string
	value node
}

func parseNode(b []byte) (node, error) {
	return decodeNode(jsontext.NewDecoder(bytes.NewReader(b)))
}

// dataOf is the data of a record, read from its line without the rest.
func dataOf(line []byte) (node, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(line))
	if _, err := dec.ReadToken(); err != nil {
		return node{}, err
	}
	for dec.PeekKind() == '"' {
		name, err := dec.ReadToken()
		if err != nil {
			return node{}, err
		}
		if name.String() == "data" {
			return decodeNode(dec)
		}
		if err := dec.SkipValue(); err != nil {
			return node{}, err
		}
	}
	return node{}, errors.New("a record without data")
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
		n.members = append(n.members, member{key: key, value: v})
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

func (n node) isObject() bool { return n.kind == objectNode }

// jsonText keeps the producer's order of members, which jsonb would not.
func (n node) jsonText() string {
	return string(n.appendJSON(nil, false))
}

// appendJSON writes the node after b. inKeyOrder puts the members of
// every object in the order of their keys: two objects that differ only
// in the order they were written in are then written alike.
func (n node) appendJSON(b []byte, inKeyOrder bool) []byte {
	switch n.kind {
	case scalarNode:
		return n.appendScalar(b)
	case objectNode:
		return n.appendObject(b, inKeyOrder)
	case arrayNode:
		return n.appendArray(b, inKeyOrder)
	}
	return b
}

func (n node) appendScalar(b []byte) []byte {
	if n.isText {
		return appendQuoted(b, n.scalar)
	}
	return append(b, n.scalar...)
}

func (n node) appendObject(b []byte, inKeyOrder bool) []byte {
	members := n.members
	if inKeyOrder {
		members = byKey(members)
	}
	b = append(b, '{')
	for i, m := range members {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendQuoted(b, m.key)
		b = append(b, ':')
		b = m.value.appendJSON(b, inKeyOrder)
	}
	return append(b, '}')
}

func byKey(members []member) []member {
	sorted := slices.Clone(members)
	slices.SortStableFunc(sorted, func(a, b member) int { return cmp.Compare(a.key, b.key) })
	return sorted
}

func (n node) appendArray(b []byte, inKeyOrder bool) []byte {
	b = append(b, '[')
	for i, item := range n.items {
		if i > 0 {
			b = append(b, ',')
		}
		b = item.appendJSON(b, inKeyOrder)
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
		m.value.walk(f)
	}
	for _, item := range n.items {
		item.walk(f)
	}
}

// texts are the strings an object has of its own, and those of its lists:
// what a search finds an object by. Not those of the objects in it, which
// are objects of their own.
func (n node) texts() []string {
	var texts []string
	for _, m := range n.members {
		texts = append(texts, m.value.strings()...)
	}
	return texts
}

// strings is the string a value is, or those a list holds.
func (n node) strings() []string {
	if n.isText {
		return []string{n.scalar}
	}
	var held []string
	for _, item := range n.items {
		if item.isText {
			held = append(held, item.scalar)
		}
	}
	return held
}
