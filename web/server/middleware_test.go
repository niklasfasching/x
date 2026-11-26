package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProxyHandlerForwardsExternalRequest(t *testing.T) {
	h, err := ProxyHandler("http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	p := h.(*httputil.ReverseProxy)
	p.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Host != "app.example.com" || r.Header.Get("X-Forwarded-Host") != "app.example.com" ||
			r.Header.Get("X-Forwarded-Proto") != "https" {
			t.Fatalf("bad forwarded request: host=%q headers=%v", r.Host, r.Header)
		}
		return &http.Response{StatusCode: 204, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	r := httptest.NewRequest("GET", "https://app.example.com/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatalf("unexpected status: %d", w.Code)
	}
}

func TestResponseWriter(t *testing.T) {
	for _, tc := range []struct {
		name          string
		write         func(http.ResponseWriter)
		status, count int
	}{
		{"implicit", func(w http.ResponseWriter) { w.Write([]byte("hello")) }, 200, 5},
		{"5xx", func(w http.ResponseWriter) { w.WriteHeader(503); w.Write([]byte("no")) }, 503, 2},
		{"first final status wins", func(w http.ResponseWriter) { w.WriteHeader(201); w.WriteHeader(500) }, 201, 0},
		{"flush commits 200", func(w http.ResponseWriter) { w.(http.Flusher).Flush(); w.WriteHeader(500) }, 200, 0},
		{"informational then final", func(w http.ResponseWriter) { w.WriteHeader(103); w.WriteHeader(502) }, 502, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &responseWriter{ResponseWriter: httptest.NewRecorder()}
			tc.write(w)
			if w.status != tc.status || w.count != tc.count {
				t.Fatalf("status=%d count=%d, want %d %d", w.status, w.count, tc.status, tc.count)
			}
		})
	}
}
