package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAMatchThatIsNotKnownIsRefused(t *testing.T) {
	h, _ := mustHandler(t)

	for _, url := range []string{"/api/search?q=openssl&match=suffix", "/api/search?q=openssl&match=contains", "/api/hosts?host=node&match=contains"} {
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
		if resp.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400: it must not be answered as another match", url, resp.Code)
		}
	}
}

func TestAStartOfAValueTooShortToNarrowTheSearchIsRefused(t *testing.T) {
	h, _ := mustHandler(t)
	mustPost(t, h, line(hostA, "net", "2026-12-01T00:00:00Z", `{"interfaces":[{"name":"lo"}]}`))

	for url, want := range map[string]int{
		"/api/search?q=lo&match=prefix":   http.StatusBadRequest,
		"/api/search?q=lo":                http.StatusOK,
		"/api/search?q=lo0&match=prefix":  http.StatusOK,
		"/api/hosts?host=no&match=prefix": http.StatusBadRequest,
		"/api/hosts?host=no":              http.StatusOK,
		`/api/found?producer=hostfacts&kind=net&object={"name":"lo"}&per_host=[]&q=lo&match=prefix`: http.StatusBadRequest,
		`/api/found?producer=hostfacts&kind=net&object={"name":"lo"}&per_host=[]&q=lo`:              http.StatusOK,
	} {
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, url, nil))
		if resp.Code != want {
			t.Errorf("GET %s = %d, want %d: a whole value may be short, the start of one not", url, resp.Code, want)
		}
	}
}
