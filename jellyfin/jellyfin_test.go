package jellyfin

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/niklasfasching/x/web"
)

type stubCatalog struct {
	items map[string]Item
	data  map[string][]byte
	store map[string]map[string]UserData
}

func (c *stubCatalog) Get(u, id string) UserData { return c.store[u][id] }
func (c *stubCatalog) Update(u, id string, fn func(*UserData)) error {
	if c.store[u] == nil {
		c.store[u] = map[string]UserData{}
	}
	d := c.store[u][id]
	fn(&d)
	c.store[u][id] = d
	return nil
}
func (c *stubCatalog) List(u string, keep func(UserData) bool) (ids []string) {
	for id, d := range c.store[u] {
		if keep(d) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *stubCatalog) Libraries(*http.Request) []Item {
	return []Item{{Id: "lib1", Name: "Videos", Type: "CollectionFolder", IsFolder: true}}
}

func (c *stubCatalog) ByIDs(_ *http.Request, ids []string) (xs []Item) {
	for _, id := range ids {
		if it, ok := c.items[id]; ok {
			xs = append(xs, it)
		}
	}
	return xs
}

func (c *stubCatalog) Children(_ *http.Request, parentID string) (xs []Item) {
	for _, it := range c.items {
		if parentID == "" || it.ParentId == parentID {
			xs = append(xs, it)
		}
	}
	return xs
}

func (c *stubCatalog) Items(r *http.Request) List {
	if r.URL.Query().Get("isFavorite") == "true" {
		u, _ := web.AuthSubject[Claim](r.Context())
		return Page(r, c.ByIDs(r, c.List(u.User, func(d UserData) bool { return d.IsFavorite })))
	}
	return Page(r, c.Children(r, r.URL.Query().Get("parentId")))
}

func (c *stubCatalog) Open(_ *http.Request, id, _ string) (io.ReadSeeker, string, error) {
	return bytes.NewReader(c.data[id]), "video/mp4", nil
}

func (c *stubCatalog) Image(w http.ResponseWriter, r *http.Request, id, _, _ string) {
	if _, ok := c.items[id]; !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Write([]byte("jpg"))
}

func (c *stubCatalog) PlaybackInfo(*http.Request, string, string) ([]MediaSource, error) {
	return nil, nil
}
func (c *stubCatalog) Segments(*http.Request, string) []Segment { return nil }
func (c *stubCatalog) Similar(*http.Request, string) []Item     { return nil }
func (c *stubCatalog) NextUp(*http.Request, string) []Item      { return nil }

func TestServer(t *testing.T) {
	cat := &stubCatalog{
		items: map[string]Item{
			"v1": {Id: "v1", ParentId: "lib1", Name: "Clip", Type: "Movie", RunTimeTicks: 1000},
		},
		data:  map[string][]byte{"v1": []byte("0123456789")},
		store: map[string]map[string]UserData{},
	}
	srv := New(&Server{
		Name: "demo", Auth: web.NewAuth[Claim]("secret"), Catalog: cat, Store: cat,
		Login: func(u, p string) bool { return u != "" && p == "pw" },
	})

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("POST", "/Users/AuthenticateByName",
		strings.NewReader(`{"Username":"alice","Pw":"pw"}`)))
	if w.Code != 200 {
		t.Fatalf("auth: %d %s", w.Code, w.Body)
	}
	var authRes struct{ AccessToken string }
	if err := json.Unmarshal(w.Body.Bytes(), &authRes); err != nil || authRes.AccessToken == "" {
		t.Fatalf("token: %v %s", err, w.Body)
	}

	req := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", `MediaBrowser Token="`+authRes.AccessToken+`"`)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, r)
		return rec
	}

	if w := req("GET", "/UserViews", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"Videos"`) {
		t.Fatalf("views: %d %s", w.Code, w.Body)
	}
	if w := req("POST", "/Users/u/FavoriteItems/v1", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"IsFavorite":true`) {
		t.Fatalf("fav: %d %s", w.Code, w.Body)
	}
	if w := req("GET", "/Items?isFavorite=true", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"Clip"`) {
		t.Fatalf("fav list: %d %s", w.Code, w.Body)
	}

	w = req("POST", "/Items/v1/PlaybackInfo", `{}`)
	var pb struct{ MediaSources []MediaSource }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &pb) != nil || len(pb.MediaSources) != 1 {
		t.Fatalf("playbackinfo: %d %s", w.Code, w.Body)
	}

	r := httptest.NewRequest("GET", "/Videos/v1/stream?mediaSourceId="+pb.MediaSources[0].Id, nil)
	r.Header.Set("Range", "bytes=2-5")
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "2345" {
		t.Fatalf("stream: %d %q", w.Code, w.Body.String())
	}

	if w := req("POST", "/Sessions/Playing/Stopped", `{"ItemId":"v1","PositionTicks":900}`); w.Code != 204 {
		t.Fatalf("stopped: %d", w.Code)
	}
	if w := req("GET", "/Items/v1", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"Played":true`) {
		t.Fatalf("played after 80%%: %d %s", w.Code, w.Body)
	}
}
