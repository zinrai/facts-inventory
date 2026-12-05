package main

import (
	"maps"
	"slices"
)

// indexedObjects returns the objects in n that have a string of their
// own: a package, a disk, a BIOS. Each as it was written, whole:
// nothing is taken out of an object to make two of them alike, as a
// serial would have to be for two servers of one model. Which properties
// tell one piece of hardware from another is what a kind's data means,
// and nothing before a consumer of that kind knows it.
//
// An object without one, such as the whole data of dpkg, which only holds
// the packages, or one that counts the CPUs beside their list, is left
// out: a search is for a string, and it would be stored for every host
// to be found by none. Each once, in one order whatever the
// order they were written in.
func indexedObjects(n node) []string {
	written := map[string]bool{}
	n.walk(func(o node) {
		if o.hasText() {
			written[o.JSON()] = true
		}
	})
	return slices.Sorted(maps.Keys(written))
}
