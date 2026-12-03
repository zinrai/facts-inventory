package main

import "errors"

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

// parseMatch reads the match a client asks for; none is matchIs.
func parseMatch(s string) (match, error) {
	if s == "" {
		return matchIs, nil
	}
	if valuesBy[match(s)] == "" {
		return "", errors.New("match is is, prefix or contains")
	}
	return match(s), nil
}
