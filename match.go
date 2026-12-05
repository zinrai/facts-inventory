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
	matchIs     match = "is"
	matchPrefix match = "prefix"
)

// matchBy are the ways to match a value, as conditions on a column named
// value. A prefix is a range: in the C collation every string that starts
// with $1 sorts from $1 up to $1 followed by the highest code point.
//
// No match for what contains $1: no index has a range for it, so every
// value is read, which takes longer with every host and every version of
// a package. The question asked of the search names its value, or the
// start of it; what is known by its middle alone is looked for in the
// records.
var matchBy = map[match]string{
	matchIs:     `value = $1`,
	matchPrefix: `value >= $1 AND value < $1 || chr(1114111)`,
}

// parseMatch reads the match a client asks for; none is matchIs.
func parseMatch(s string) (match, error) {
	if s == "" {
		return matchIs, nil
	}
	if matchBy[match(s)] == "" {
		return "", errors.New("match is is or prefix")
	}
	return match(s), nil
}

// shortestPart is how many characters at least are searched for as the
// start of a value. Fewer start the values of a great many objects, as
// "a" does: the search would group them all to answer the first
// of its rows, which says only to narrow it, and takes longer with every
// host. A whole value may be as short as it is.
const shortestPart = 3

func checkPart(q string, m match) error {
	if m != matchIs && utf8.RuneCountInString(q) < shortestPart {
		return fmt.Errorf("%q is shorter than %d characters: too short to search for what starts with it", q, shortestPart)
	}
	return nil
}
