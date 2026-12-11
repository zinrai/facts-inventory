package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"time"
)

// newHandler serves the API, and no pages: a page is one of its clients,
// as is whatever hands the records to another system. No TLS,
// authentication or authorization: a proxy in front does them, and renews
// certificates and checks credentials better than a handler of its own
// would.
func newHandler(s *store, scans scans) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/records", func(w http.ResponseWriter, r *http.Request) {
		if !asksOnly(w, r) {
			return
		}
		postRecords(w, r, s)
	})
	mux.HandleFunc("GET /api/records", func(w http.ResponseWriter, r *http.Request) {
		if !asksOnly(w, r, "producer", "kind", "machine_id") {
			return
		}
		getRecords(w, r, s, scans)
	})
	mux.HandleFunc("GET /api/hosts", func(w http.ResponseWriter, r *http.Request) {
		if !asksOnly(w, r, "host", "match", "oldest_before", "received_before", "received_since", "limit") {
			return
		}
		getHosts(w, r, s, scans)
	})
	mux.HandleFunc("GET /api/hosts/{machine_id}", func(w http.ResponseWriter, r *http.Request) {
		if !asksOnly(w, r) {
			return
		}
		getHost(w, r, s)
	})
	mux.HandleFunc("DELETE /api/hosts/{machine_id}", func(w http.ResponseWriter, r *http.Request) {
		if !asksOnly(w, r) {
			return
		}
		deleteHost(w, r, s)
	})
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		if !asksOnly(w, r, "q", "match") {
			return
		}
		getSearch(w, r, s, scans)
	})
	mux.HandleFunc("GET /api/found", func(w http.ResponseWriter, r *http.Request) {
		if !asksOnly(w, r, "producer", "kind", "object") {
			return
		}
		getFound(w, r, s, scans)
	})
	return mux
}

// asksOnly refuses a request with a parameter its operation does not
// have, as one a later facts-inventory has. Refused, not left out of what
// is asked: the answer would be to another question, and a delete
// narrowed by such a parameter would delete the whole.
func asksOnly(w http.ResponseWriter, r *http.Request, parameters ...string) bool {
	for name := range r.URL.Query() {
		if !slices.Contains(parameters, name) {
			http.Error(w, fmt.Sprintf("%s is not a parameter of %s %s", name, r.Method, r.URL.Path), http.StatusBadRequest)
			return false
		}
	}
	return true
}

// orEmpty keeps a list without items from being sent as null.
func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// stall is how long a client may take to read what is written to it. One
// that reads no more would otherwise hold its connection to the database,
// and a scan its place, until it goes away.
const stall = 30 * time.Second

// unstalled writes to a client and gives up on one that stalls. For each
// write, not for the answer as a whole: the records of every host take
// minutes to send to a client that reads them steadily.
type unstalled struct {
	w http.ResponseWriter
}

func (u unstalled) Write(p []byte) (int, error) {
	// The error is of a writer that has no deadline to set, as a test's:
	// it is written to all the same.
	http.NewResponseController(u.w).SetWriteDeadline(time.Now().Add(stall))
	return u.w.Write(p)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(unstalled{w}).Encode(v)
}

func serverError(w http.ResponseWriter, doing string, err error) {
	log.Printf("%s: %v", doing, err)
	http.Error(w, doing+" failed", http.StatusInternalServerError)
}
