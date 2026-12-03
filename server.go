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

// newHandler serves the API and the pages. No TLS, authentication or
// authorization: a proxy in front does them, and renews certificates and
// checks credentials better than a handler of its own would.
func newHandler(s *store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/records", func(w http.ResponseWriter, r *http.Request) {
		postRecords(w, r, s)
	})
	mux.HandleFunc("GET /api/hosts", func(w http.ResponseWriter, r *http.Request) {
		hosts, err := s.hosts(r.Context())
		if err != nil {
			log.Printf("listing hosts: %v", err)
			http.Error(w, "hosts could not be read", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(hosts)
	})
	mux.HandleFunc("GET /api/hosts/{machine_id}", func(w http.ResponseWriter, r *http.Request) {
		getHostRecords(w, r, s)
	})
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		searchAPI(w, r, s)
	})
	mux.HandleFunc("GET /api/found", func(w http.ResponseWriter, r *http.Request) {
		foundAPI(w, r, s)
	})
	addPages(mux, s)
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
	fmt.Fprintf(w, "stored %d, not newer %d\n", res.stored, res.notNewer)
}

func refuse(w http.ResponseWriter, r *http.Request, status int, err error) {
	log.Printf("%s: %d: %v", r.RemoteAddr, status, err)
	http.Error(w, err.Error(), status)
}

func getHostRecords(w http.ResponseWriter, r *http.Request, s *store) {
	records, err := s.hostRecords(r.Context(), r.PathValue("machine_id"))
	if errors.Is(err, errNoHost) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("reading host %s: %v", r.PathValue("machine_id"), err)
		http.Error(w, "records could not be read", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/jsonl")
	for _, rec := range records {
		w.Write(rec.line)
		w.Write([]byte("\n"))
	}
}

// searchAPI answers what the search page shows, for scripts:
// GET /api/search?q=VALUE[&match=prefix].
func searchAPI(w http.ResponseWriter, r *http.Request, s *store) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		http.Error(w, "q is required", http.StatusBadRequest)
		return
	}
	prefix := r.URL.Query().Get("match") == "prefix"
	rows, truncated, err := s.search(r.Context(), q, prefix)
	if err != nil {
		serverError(w, "searching", err)
		return
	}
	hosts, err := s.searchHosts(r.Context(), q, prefix)
	if err != nil {
		serverError(w, "searching hosts", err)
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
	type host struct {
		MachineID string `json:"machine_id"`
		Host      string `json:"host"`
	}
	out := struct {
		Hosts     []host `json:"hosts"`
		Rows      []row  `json:"rows"`
		Truncated bool   `json:"truncated"`
	}{Hosts: []host{}, Rows: []row{}, Truncated: truncated}
	for _, h := range hosts {
		out.Hosts = append(out.Hosts, host{h.MachineID, h.Host})
	}
	for _, f := range rows {
		perHost := f.PerHost
		if perHost == nil {
			perHost = []string{}
		}
		found := "/api" + f.FoundURL()
		out.Rows = append(out.Rows, row{f.Producer, f.Kind, json.RawMessage(f.Object.JSON()), perHost, f.Hosts, found})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// foundAPI answers the hosts a search row describes, as its found URL
// names them.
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
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(hosts)
}
