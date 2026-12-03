package main

import (
	"bytes"
	"embed"
	"encoding/csv"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

//go:embed web
var web embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"since": since,
	"iso":   func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
}).ParseFS(web, "web/*.html"))

type searchPage struct {
	Title     string
	Nav       string
	Q         string
	Prefix    bool
	Searched  bool
	HostCount int
	Hosts     []namedHost
	Groups    []searchGroup
	Truncated bool
}

// searchGroup is the rows of one producer and kind, shown as one table
// whose columns are the keys of all its objects: a kind may hold objects of
// several shapes, as hostfacts' net holds interfaces and addresses.
type searchGroup struct {
	Producer string
	Kind     string
	Columns  []string
	Rows     []searchRow
}

// Marked tells whether a cell holds the value searched for, so that the
// page can show why a row matched.
func (p searchPage) Marked(n node) bool {
	if n.IsArray() {
		return p.anyMarked(n.items)
	}
	if !n.isText {
		return false
	}
	if p.Prefix {
		return strings.HasPrefix(n.scalar, p.Q)
	}
	return n.scalar == p.Q
}

func (p searchPage) anyMarked(items []node) bool {
	for _, item := range items {
		if p.Marked(item) {
			return true
		}
	}
	return false
}

type recordView struct {
	storedRecord
	Data node
}

// addPages serves the pages. They show records from the shape of their
// data, whatever their kind: what a kind's data means is for the reader,
// not for the inventory.
func addPages(mux *http.ServeMux, s *store) {
	static, _ := fs.Sub(web, "web/static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		searchPageHandler(w, r, s)
	})
	mux.HandleFunc("GET /hosts", func(w http.ResponseWriter, r *http.Request) {
		hosts, err := s.hosts(r.Context())
		if err != nil {
			serverError(w, "listing hosts", err)
			return
		}
		render(w, "hosts.html", map[string]any{"Title": "Hosts", "Nav": "hosts", "Hosts": hosts})
	})
	mux.HandleFunc("GET /hosts/{machine_id}", func(w http.ResponseWriter, r *http.Request) {
		hostPage(w, r, s)
	})
	mux.HandleFunc("GET /found", func(w http.ResponseWriter, r *http.Request) {
		foundPage(w, r, s)
	})
}

func searchPageHandler(w http.ResponseWriter, r *http.Request, s *store) {
	p := searchPage{
		Title:  "Search",
		Nav:    "search",
		Q:      strings.TrimSpace(r.URL.Query().Get("q")),
		Prefix: r.URL.Query().Get("match") == "prefix",
	}
	var err error
	p.HostCount, err = s.hostCount(r.Context())
	if err != nil {
		serverError(w, "counting hosts", err)
		return
	}
	if p.Q == "" {
		render(w, "search.html", p)
		return
	}
	var rows []searchRow
	rows, p.Truncated, err = s.search(r.Context(), p.Q, p.Prefix)
	if err != nil {
		serverError(w, "searching", err)
		return
	}
	p.Hosts, err = s.searchHosts(r.Context(), p.Q, p.Prefix)
	if err != nil {
		serverError(w, "searching hosts", err)
		return
	}
	p.Searched = true
	p.Title = p.Q
	p.Groups = p.groupRows(rows)
	render(w, "search.html", p)
}

// groupRows splits rows, which come ordered by producer and kind, into one
// group per producer and kind.
func (p searchPage) groupRows(rows []searchRow) []searchGroup {
	var groups []searchGroup
	for _, r := range rows {
		last := len(groups) - 1
		if last < 0 || groups[last].Producer != r.Producer || groups[last].Kind != r.Kind {
			groups = append(groups, searchGroup{Producer: r.Producer, Kind: r.Kind})
			last++
		}
		groups[last].Rows = append(groups[last].Rows, r)
	}
	for i := range groups {
		groups[i].Columns = p.columns(groups[i].Rows)
	}
	return groups
}

// columns returns the keys of the rows' objects with the per-host ones
// last, and the columns that hold the value searched for first: on a
// narrow screen the rest of a wide table is out of sight, and the row would
// not show why it matched.
func (p searchPage) columns(rows []searchRow) []string {
	var objects []node
	var perHost []string
	for _, r := range rows {
		objects = append(objects, r.Object)
		perHost = appendMissing(perHost, r.PerHost)
	}
	var hit, rest []string
	for _, c := range columnsOf(objects) {
		if p.columnHit(c, rows) {
			hit = append(hit, c)
		} else {
			rest = append(rest, c)
		}
	}
	return slices.Concat(hit, rest, perHost)
}

func (p searchPage) columnHit(column string, rows []searchRow) bool {
	for _, r := range rows {
		if p.Marked(r.Object.Get(column)) {
			return true
		}
	}
	return false
}

func hostPage(w http.ResponseWriter, r *http.Request, s *store) {
	machineID := r.PathValue("machine_id")
	records, err := s.hostRecords(r.Context(), machineID)
	if errors.Is(err, errNoHost) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, "reading host "+machineID, err)
		return
	}
	var views []recordView
	for _, rec := range records {
		data, err := parseNode(rec.Data)
		if err != nil {
			serverError(w, "reading host "+machineID, err)
			return
		}
		views = append(views, recordView{storedRecord: rec, Data: data})
	}
	render(w, "host.html", map[string]any{
		"Title": records[len(records)-1].Host, "Nav": "hosts",
		"MachineID": machineID, "Host": records[len(records)-1].Host, "Records": views,
	})
}

// foundPage shows the hosts a search row describes, as a page or, for
// handing to other tools, as host names or CSV.
func foundPage(w http.ResponseWriter, r *http.Request, s *store) {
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
	switch r.URL.Query().Get("format") {
	case "txt":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte(hostNames(hosts)))
	case "csv":
		writeHostsCSV(w, hosts, f.PerHost)
	default:
		render(w, "found.html", map[string]any{
			"Title": f.Kind + " from " + f.Producer, "Nav": "search",
			"Producer": f.Producer, "Kind": f.Kind, "Object": f.Object, "PerHost": f.PerHost,
			"Q": f.Q, "Prefix": f.Prefix,
			"Hosts": hosts, "Names": hostNames(hosts), "TextURL": f.url("txt"), "CSVURL": f.url("csv"),
		})
	}
}

// hostNames lists one host name a line, as ansible --limit @FILE reads it.
func hostNames(hosts []foundHost) string {
	var b strings.Builder
	for _, h := range hosts {
		b.WriteString(h.Host)
		b.WriteByte('\n')
	}
	return b.String()
}

func writeHostsCSV(w http.ResponseWriter, hosts []foundHost, perHost []string) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="hosts.csv"`)
	cw := csv.NewWriter(w)
	cw.Write(slices.Concat([]string{"host", "machine_id", "generated_at", "received_at"}, perHost))
	for _, h := range hosts {
		row := []string{h.Host, h.MachineID, h.GeneratedAt.Format(time.RFC3339), h.ReceivedAt.Format(time.RFC3339)}
		for _, k := range perHost {
			row = append(row, h.Own[k])
		}
		cw.Write(row)
	}
	cw.Flush()
}

func serverError(w http.ResponseWriter, doing string, err error) {
	log.Printf("%s: %v", doing, err)
	http.Error(w, doing+" failed", http.StatusInternalServerError)
}

func render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	// Rendered to a buffer first, not to w: a template error would
	// otherwise leave half a page sent with 200.
	if err := pages.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("rendering %s: %v", name, err)
		http.Error(w, "page could not be rendered", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(buf.Bytes())
}

func since(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return ago(int(d.Minutes()), "minute")
	case d < 48*time.Hour:
		return ago(int(d.Hours()), "hour")
	default:
		return ago(int(d.Hours()/24), "day")
	}
}

func ago(n int, unit string) string {
	if n == 1 {
		return "1 " + unit + " ago"
	}
	return fmt.Sprintf("%d %ss ago", n, unit)
}
