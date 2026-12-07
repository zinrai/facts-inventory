package main

import (
	"fmt"
	"net/http"
)

// scans are the scans being served: the requests that read a range of
// what is kept or all of it, not one thing by its key. Those are the hosts
// of a search row, the records of a kind, and hosts and values by the
// start of them or by a time. A person presses what leads to them as often as
// it is there to press, and without a bound they take every connection
// to the database while a request for one host waits.
type scans chan struct{}

// newScans serves at most n scans at once. Fewer than the connections
// by two at least: one makes the records searchable, and one or more
// stay for the requests by a key and the records arriving. The number is
// given, not worked out from the connections: the PostgreSQL is shared
// by every facts-inventory that runs, and how many scans it serves at
// once is for whoever sized it to say.
func newScans(n int, connections int32) (scans, error) {
	if n < 1 || int32(n) > connections-2 {
		return nil, fmt.Errorf("-max-scans is %d and must be at least 1 and at most the %d of -max-connections less 2: one makes the records searchable, and the rest serve the requests by a key and the records arriving", n, connections)
	}
	return make(scans, n), nil
}

// enter takes a place for a request that is a scan, and tells whether it
// may be served. Not waiting for a place: who gets no answer presses
// again, and the line only grows. leave is told the same isScan: it gives
// back the place enter took, and waits for ever for one that was not
// taken.
func (s scans) enter(isScan bool) bool {
	if !isScan {
		return true
	}
	select {
	case s <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s scans) leave(isScan bool) {
	if isScan {
		<-s
	}
}

// busy tells a client that its request was not served and may be asked
// again: nothing is wrong with it.
func busy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	http.Error(w, "busy: as many scans as are served at once are being served; ask again shortly", http.StatusServiceUnavailable)
}
