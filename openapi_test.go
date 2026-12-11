package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
)

const jsonLines = "application/jsonl"

var specification, specificationRoutes = loadSpecification()

func loadSpecification() (*openapi3.T, routers.Router) {
	loader := openapi3.NewLoader()
	// record.schema.json, which openapi.yaml names for a line of records.
	loader.IsExternalRefsAllowed = true
	doc, err := loader.LoadFromFile("openapi.yaml")
	if err != nil {
		panic(err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		panic(err)
	}
	// Routes by path alone: the specification names no server, and the
	// tests ask none.
	doc.Servers = nil
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		panic(err)
	}
	return doc, router
}

func TestEveryOperationAnswersAsTheSpecificationDescribes(t *testing.T) {
	h, _ := mustHandler(t)
	pkg := `{"packages":[{"name":"openssl","version":"3.0.1"}]}`
	mustPost(t, h, line(hostA, "dpkg", "2026-12-01T00:00:00Z", pkg)+line(hostB, "dpkg", "2026-12-01T00:00:00Z", pkg))
	var search struct {
		Rows []struct {
			Found string `json:"found"`
		} `json:"rows"`
	}
	if err := json.Unmarshal([]byte(get(t, h, "/api/search?q=openssl")), &search); err != nil || len(search.Rows) != 1 {
		t.Fatalf("search for openssl = %+v, %v, want one row", search, err)
	}

	for _, url := range []string{
		"/api/records?producer=hostfacts&kind=dpkg",
		"/api/hosts?host=node&match=prefix",
		"/api/hosts?host=node&match=prefix&limit=1",
		"/api/hosts?oldest_before=2026-12-02T00:00:00Z",
		"/api/hosts?received_before=2026-12-02T00:00:00Z",
		"/api/hosts?oldest_before=2026-12-02T00:00:00Z&received_since=2026-12-01T00:00:00Z",
		"/api/hosts/" + hostA,
		"/api/search?q=open&match=prefix",
		search.Rows[0].Found,
	} {
		get(t, h, url)
	}
	// The refusals too: a client is told what they look like.
	for _, url := range []string{"/api/records", "/api/hosts", "/api/hosts/" + strings.Repeat("0", 32), "/api/hosts?match=suffix", "/api/hosts?oldest_before=yesterday", "/api/search", "/api/search?q=a&match=suffix", "/api/found"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, url, nil))
	}
	post(h, "not a record\n")
	mustDelete(t, h, hostA)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/api/hosts/"+hostA, nil))

	for _, operation := range operations(specification) {
		if _, asked := h.asked.Load(operation); !asked {
			t.Errorf("%s is in openapi.yaml and was not asked here", operation)
		}
	}
}

// A parameter of a later facts-inventory must not be read as none: the
// answer would be to another question.
func TestParameterAnOperationDoesNotHaveIsRefused(t *testing.T) {
	h, _ := mustHandler(t)

	for _, operation := range operations(specification) {
		method, path, _ := strings.Cut(operation, " ")
		url := strings.ReplaceAll(path, "{machine_id}", hostA) + "?later=1"
		answer := httptest.NewRecorder()
		h.ServeHTTP(answer, httptest.NewRequest(method, url, nil))
		if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), "later is not a parameter") {
			t.Errorf("%s %s = %d %q, want 400 naming later", method, url, answer.Code, answer.Body.String())
		}
	}
}

// The parameters are named twice, in openapi.yaml and where the
// operations are served; one named in the first alone would be refused.
func TestEveryParameterOfTheSpecificationIsOneItsOperationHas(t *testing.T) {
	h, _ := mustHandler(t)

	for path, item := range specification.Paths.Map() {
		for method, operation := range item.Operations() {
			for _, name := range queryParameters(operation) {
				url := strings.ReplaceAll(path, "{machine_id}", hostA) + "?" + name + "=1"
				answer := httptest.NewRecorder()
				// Not held to openapi.yaml: a value of 1 is no question
				// it describes an answer to, and only the name is tried.
				h.h.ServeHTTP(answer, httptest.NewRequest(method, url, nil))
				if strings.Contains(answer.Body.String(), "is not a parameter") {
					t.Errorf("%s %s = %q, and openapi.yaml names %s", method, url, answer.Body.String(), name)
				}
			}
		}
	}
}

func queryParameters(operation *openapi3.Operation) []string {
	var names []string
	for _, p := range operation.Parameters {
		if p.Value.In == "query" {
			names = append(names, p.Value.Name)
		}
	}
	return names
}

// operations lists what openapi.yaml describes, as "GET /api/hosts".
func operations(doc *openapi3.T) []string {
	var list []string
	for path, item := range doc.Paths.Map() {
		list = append(list, operationsOf(path, item)...)
	}
	return list
}

func operationsOf(path string, item *openapi3.PathItem) []string {
	var list []string
	for method := range item.Operations() {
		list = append(list, method+" "+path)
	}
	return list
}

// described is a handler whose every answer is held to openapi.yaml, so
// that the tests fail when the two part: a request it does not name, a
// status it does not give, a body that is not what it describes.
type described struct {
	t *testing.T
	h http.Handler
	// s is the store behind h, for the helpers that make what a test
	// sent searchable.
	s *store
	// asked is the operations that were answered. A sync.Map, not a map:
	// a test asks from several goroutines at once.
	asked *sync.Map
}

func (d described) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.t.Helper()
	answer := httptest.NewRecorder()
	d.h.ServeHTTP(answer, r)
	d.check(r, answer)
	for name, values := range answer.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.Code)
	w.Write(answer.Body.Bytes())
}

func (d described) check(r *http.Request, answer *httptest.ResponseRecorder) {
	d.t.Helper()
	route, pathParams, err := specificationRoutes.FindRoute(r)
	if err != nil {
		d.t.Errorf("%s %s is not in openapi.yaml: %v", r.Method, r.URL, err)
		return
	}
	// Asked when it was answered, not when it was refused: a refusal
	// shows nothing of what the operation answers.
	if answer.Code < 300 {
		d.asked.Store(r.Method+" "+route.Path, true)
	}
	request := &openapi3filter.RequestValidationInput{
		Request: r, PathParams: pathParams, Route: route,
		// The body is the server's to check, line by line.
		Options: &openapi3filter.Options{ExcludeRequestBody: true},
	}
	// Only a request that was answered: the tests send bad ones too.
	if answer.Code == http.StatusOK {
		d.hold(r, openapi3filter.ValidateRequest(r.Context(), request))
	}
	d.hold(r, openapi3filter.ValidateResponse(r.Context(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: request, Status: answer.Code, Header: answer.Header(),
		Body: io.NopCloser(bytes.NewReader(answer.Body.Bytes())),
		// A status openapi.yaml does not give is an error, not let through.
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	}))
	content := route.Operation.Responses.Status(answer.Code)
	if content == nil || content.Value.Content[jsonLines] == nil {
		return
	}
	// By hand: the validator lets a body of JSON Lines through unread.
	d.checkLines(r, content.Value.Content[jsonLines].ItemSchema.Value, answer.Body.String())
}

func (d described) checkLines(r *http.Request, record *openapi3.Schema, body string) {
	d.t.Helper()
	for i, text := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		var v any
		if err := json.Unmarshal([]byte(text), &v); err != nil {
			d.t.Errorf("%s %s: line %d: %v", r.Method, r.URL, i+1, err)
			continue
		}
		if err := record.VisitJSON(v, openapi3.EnableJSONSchema2020()); err != nil {
			d.t.Errorf("%s %s: line %d is not what openapi.yaml describes: %v", r.Method, r.URL, i+1, err)
		}
	}
}

func (d described) hold(r *http.Request, err error) {
	d.t.Helper()
	if err != nil {
		d.t.Errorf("%s %s is not what openapi.yaml describes: %v", r.Method, r.URL, err)
	}
}
