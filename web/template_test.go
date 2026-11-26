package web

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/niklasfasching/x/snap"
)

func TestQuery(t *testing.T) {
	c := &Context{Request: &http.Request{Form: url.Values{
		"id":   {"42"},
		"tags": {"foo", "bar"},
	}}}
	q, _ := url.QueryUnescape(string(c.Query(
		"id", "43",
		"+tags", "baz",
		"-tags", "foo",
		"oldid", "42",
	).(template.URL)))
	if q != "id=43&oldid=42&tags=bar&tags=baz" {
		t.Fatal("bad query replacement")
	}
}

func TestDecode(t *testing.T) {
	c := &Context{Request: &http.Request{Form: url.Values{
		"id":               {"42"},
		"tags":             {"foo", "bar"},
		"include-archived": {"true"},
		"excluded":         {"THIS MUST NOT BE IN THE SNAPSHOT"},
	}}}
	v := struct {
		ID              int
		Tags            []string
		IncludeArchived bool
		Excluded        string `web:"-"`
	}{}
	if err := c.Decode(&v); err != nil {
		t.Fatal("decode", err)
	}
	snap.Snap(t, v)
}

func TestFindTemplateSets(t *testing.T) {
	fs, paths := fstest.MapFS{}, []string{
		"app.gohtml",
		"misc.gohtml",
		"misc.foo.gohtml", // should be ignored
		"_lib.gohtml",
		"_lib/misc.gohtml",
		"item/_lib.gohtml",
		"item/_lib/misc.gohtml",
		"item/main.gohtml",
		"other/main.gohtml",
	}
	for _, p := range paths {
		fs[p] = &fstest.MapFile{}
	}
	sets, err := findTemplateSets(fs, false)
	if err != nil {
		t.Fatal(err)
	}
	snap.Snap(t, sets)
}

func TestDevConcurrentRequests(t *testing.T) {
	h := NewHandler(template.New(""), fstest.MapFS{
		"app.gohtml": {Data: []byte(`{{ define "GET /{$}" }}ok{{ end }}`)},
	}, true)
	wg := sync.WaitGroup{}
	for range 20 {
		wg.Go(func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
			if w.Code != 200 || w.Body.String() != "ok" {
				t.Errorf("got %d %q", w.Code, w.Body.String())
			}
		})
	}
	wg.Wait()
}
