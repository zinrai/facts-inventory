package main

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// match is how a value the hosts sent, or a host's name, is compared with
// what is asked for.
type match string

const (
	matchIs       match = "is"
	matchPrefix   match = "prefix"
	matchContains match = "contains"
)

// likeContaining is the LIKE pattern for what contains $1, with the
// characters LIKE reads as wildcards escaped: 10_0 is searched for as it
// is typed.
const likeContaining = `'%' || replace(replace(replace($1, '\', '\\'), '%', '\%'), '_', '\_') || '%'`

// matchBy are the ways to match a value, as conditions on a column named
// value. A prefix is a range: in the C collation every string that starts
// with $1 sorts from $1 up to $1 followed by the highest code point. What
// contains $1 has no such range and reads every value. LIKE, not strpos:
// a trigram index, when that takes too long, answers LIKE and nothing
// else changes.
var matchBy = map[match]string{
	matchIs:       `value = $1`,
	matchPrefix:   `value >= $1 AND value < $1 || chr(1114111)`,
	matchContains: `value LIKE ` + likeContaining,
}

// parseMatch reads the match a client asks for; none is matchIs.
func parseMatch(s string) (match, error) {
	if s == "" {
		return matchIs, nil
	}
	if matchBy[match(s)] == "" {
		return "", errors.New("match is is, prefix or contains")
	}
	return match(s), nil
}

// shortestPart is how many characters at least are searched for as the
// start or a part of a value. Fewer are in the values of nearly every
// object, as "a" is: the search would group them all to answer the first
// of its rows, which says only to narrow it, and takes longer with every
// host. A whole value may be as short as it is.
const shortestPart = 3

func checkPart(q string, m match) error {
	if m != matchIs && utf8.RuneCountInString(q) < shortestPart {
		return fmt.Errorf("%q is shorter than %d characters: too short to search for what starts with it or contains it", q, shortestPart)
	}
	return nil
}
