package main

import (
	"maps"
	"slices"
	"strings"
)

// indexedObject is an object as the search index holds it: what the hosts
// that have it have in common, as written and without the per-host
// properties at any depth, the per-host properties it had, and the values
// a host has of them, one for each object of the host that is otherwise
// the same.
type indexedObject struct {
	written string
	perHost []string
	own     []node
}

// indexedObjects returns the objects in n that have at least one value of
// their own: a package, a disk, a BIOS. An object that only holds other
// objects or lists, such as the whole data of dpkg, is left out: it would
// differ on every host and match nothing a person searches for. In the
// order of what they have in common, so that every request stores the
// same objects in the same order.
func indexedObjects(n node, perHost []string) []indexedObject {
	byCommon := map[string]*indexedObject{}
	n.walk(func(o node) {
		if !o.hasScalar() {
			return
		}
		own := o.own(perHost)
		o = o.stripped(perHost)
		// By what is in common and by which properties are the host's
		// own: a disk without a serial is not a disk whose serial differs.
		key := o.JSON() + strings.Join(own.keys(), ",")
		if byCommon[key] == nil {
			byCommon[key] = &indexedObject{written: o.JSON(), perHost: own.keys()}
		}
		if len(own.members) > 0 {
			byCommon[key].own = append(byCommon[key].own, own)
		}
	})
	objects := make([]indexedObject, 0, len(byCommon))
	for _, key := range slices.Sorted(maps.Keys(byCommon)) {
		objects = append(objects, *byCommon[key])
	}
	return objects
}

// stripped is the value without the per-host properties, at any depth: a
// list of memory modules is the same on two servers once the serials are
// out of it.
func (n node) stripped(perHost []string) node {
	out := node{kind: n.kind, scalar: n.scalar, isText: n.isText}
	for _, m := range n.members {
		if !slices.Contains(perHost, m.Key) {
			out.members = append(out.members, member{Key: m.Key, Value: m.Value.stripped(perHost)})
		}
	}
	for _, item := range n.items {
		out.items = append(out.items, item.stripped(perHost))
	}
	return out
}

// own is the object's per-host properties, in the order of their names:
// two producers' versions that write them in another order mean the same.
func (n node) own(perHost []string) node {
	out := node{kind: objectNode}
	for _, m := range n.sortedMembers() {
		if slices.Contains(perHost, m.Key) {
			out.members = append(out.members, m)
		}
	}
	return out
}
