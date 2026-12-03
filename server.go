package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

// maxBody bounds a POST. hostfacts-dpkg writes about 100 KB; a body far
// larger is not a record file.
const maxBody = 32 << 20

// newHandler serves the API, and no pages: a page is one of its clients,
// as is whatever hands the records to another system. No TLS,
// authentication or authorization: a proxy in front does them, and renews
// certificates and checks credentials better than a handler of its own
// would.
func newHandler(s *store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/records", func(w http.ResponseWriter, r *http.Request) {
		postRecords(w, r, s)
	})
	mux.HandleFunc("GET /api/records", func(w http.ResponseWriter, r *http.Request) {
		getRecords(w, r, s)
	})
	mux.HandleFunc("GET /api/hosts", func(w http.ResponseWriter, r *http.Request) {
		getHosts(w, r, s)
	})
	mux.HandleFunc("GET /api/hosts/{machine_id}", func(w http.ResponseWriter, r *http.Request) {
		getHost(w, r, s)
	})
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		searchAPI(w, r, s)
	})
	mux.HandleFunc("GET /api/found", func(w http.ResponseWriter, r *http.Request) {
		foundAPI(w, r, s)
	})
	return mux
}

func postRecords(w http.ResponseWriter, r *http.Request, s *store) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		refuse(w, r, http.StatusRequestEntityTooLarge, err)
		return
	}
	records, err := parseRecords(body)
	if err != nil {
		refuse(w, r, http.StatusUnprocessableEntity, err)
		return
	}
	res, err := s.add(r.Context(), records)
	if err != nil {
		log.Printf("%s: storing records: %v", r.RemoteAddr, err)
		http.Error(w, "records could not be stored", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "stored %d, not newer %d\n", res.stored, res.notNewer)
}

func refuse(w http.ResponseWriter, r *http.Request, status int, err error) {
	log.Printf("%s: %d: %v", r.RemoteAddr, status, err)
	http.Error(w, err.Error(), status)
}

// getRecords answers the latest records as received, one a line:
// GET /api/records[?producer=P][&kind=K][&machine_id=ID]. What it sends is
// what record.schema.json describes, so a client needs no other format.
func getRecords(w http.ResponseWriter, r *http.Request, s *store) {
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/jsonl")
	err := s.writeRecords(r.Context(), w, recordFilter{q.Get("producer"), q.Get("kind"), q.Get("machine_id")})
	if err != nil {
		log.Printf("reading records: %v", err)
		// Aborted, not answered with 500: lines may be sent already, and a
		// body that only ends early would pass for every record there is.
		panic(http.ErrAbortHandler)
	}
}

// getHosts answers the hosts:
// GET /api/hosts[?host=NAME[&match=prefix|contains]][&order=host|oldest].
func getHosts(w http.ResponseWriter, r *http.Request, s *store) {
	order := r.URL.Query().Get("order")
	if order == "" {
		order = "host"
	}
	if hostOrders[order] == "" {
		http.Error(w, "order is host or oldest", http.StatusBadRequest)
		return
	}
	m, err := parseMatch(r.URL.Query().Get("match"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hosts, err := s.hosts(r.Context(), r.URL.Query().Get("host"), m, order)
	if err != nil {
		serverError(w, "listing hosts", err)
		return
	}
	writeJSON(w, hosts)
}

// getHost answers when each record of a host was generated and received:
// GET /api/hosts/MACHINE_ID. The records themselves are
// /api/records?machine_id=MACHINE_ID, which cannot carry when they arrived.
func getHost(w http.ResponseWriter, r *http.Request, s *store) {
	machineID := r.PathValue("machine_id")
	h, err := s.host(r.Context(), machineID)
	if errors.Is(err, errNoHost) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, "reading host "+machineID, err)
		return
	}
	writeJSON(w, h)
}

// searchAPI answers what the hosts that have a value have in common:
// GET /api/search?q=VALUE[&match=prefix|contains]. A row's found is the URL of its
// hosts, for a client to follow as it is: what makes a row may change.
func searchAPI(w http.ResponseWriter, r *http.Request, s *store) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		http.Error(w, "q is required", http.StatusBadRequest)
		return
	}
	m, err := parseMatch(r.URL.Query().Get("match"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := checkPart(q, m); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rows, truncated, err := s.search(r.Context(), q, m)
	if err != nil {
		serverError(w, "searching", err)
		return
	}
	type row struct {
		Producer string          `json:"producer"`
		Kind     string          `json:"kind"`
		Object   json.RawMessage `json:"object"`
		PerHost  []string        `json:"per_host"`
		Hosts    int             `json:"hosts"`
		Found    string          `json:"found"`
	}
	out := struct {
		Rows      []row `json:"rows"`
		Truncated bool  `json:"truncated"`
	}{Rows: []row{}, Truncated: truncated}
	for _, f := range rows {
		out.Rows = append(out.Rows, row{f.Producer, f.Kind, json.RawMessage(f.Object.JSON()), orEmpty(f.PerHost), f.Hosts, f.FoundURL()})
	}
	writeJSON(w, out)
}

// foundAPI answers the hosts a search row describes, as its found URL
// names them, with the row itself: a client shows it without reading the
// URL it followed.
func foundAPI(w http.ResponseWriter, r *http.Request, s *store) {
	f, err := parseFoundQuery(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hosts, err := s.foundHosts(r.Context(), f)
	if err != nil {
		serverError(w, "reading hosts", err)
		return
	}
	writeJSON(w, struct {
		Producer string          `json:"producer"`
		Kind     string          `json:"kind"`
		Object   json.RawMessage `json:"object"`
		PerHost  []string        `json:"per_host"`
		Q        string          `json:"q"`
		Match    string          `json:"match"`
		Hosts    []foundHost     `json:"hosts"`
	}{f.Producer, f.Kind, json.RawMessage(f.Object.JSON()), orEmpty(f.PerHost), f.Q, string(f.Match), orEmpty(hosts)})
}

// orEmpty keeps a list without items from being sent as null.
func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func serverError(w http.ResponseWriter, doing string, err error) {
	log.Printf("%s: %v", doing, err)
	http.Error(w, doing+" failed", http.StatusInternalServerError)
}
