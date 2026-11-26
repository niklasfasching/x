package jellyfin

// Targets Wholphin, Findroid (latest), and Findroid v0.7.0.

import (
	"cmp"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/niklasfasching/x/web"
)

type Server struct {
	ID, Name string
	Auth     *web.Auth[Claim]
	Login    func(user, pass string) bool
	Catalog  Catalog
	Store    Store
	*http.ServeMux
	loginMu sync.Mutex
}

type Claim struct {
	User string `json:"u,omitempty"`
	Kind string `json:"k,omitempty"`
	Val  string `json:"v,omitempty"`
}

type Catalog interface {
	Libraries(r *http.Request) []Item
	Items(r *http.Request) List
	ByIDs(r *http.Request, ids []string) []Item
	Children(r *http.Request, parentID string) []Item
	Open(r *http.Request, id, srcID string) (io.ReadSeeker, string, error)
	Image(w http.ResponseWriter, r *http.Request, id, kind, tag string)
	PlaybackInfo(r *http.Request, id, srcID string) ([]MediaSource, error)
	Segments(r *http.Request, id string) []Segment
	Similar(r *http.Request, id string) []Item
	NextUp(r *http.Request, seriesID string) []Item
}

type Store interface {
	Get(user, id string) UserData
	Update(user, id string, fn func(*UserData)) error
	List(user string, keep func(UserData) bool) []string
}

type List struct {
	Items            []Item
	TotalRecordCount int
	StartIndex       int
}

type Item struct {
	Id, SeriesId, SeasonId, ParentId    string `json:",omitempty"`
	Name, ServerId, Type                string
	IsFolder                            bool
	CollectionType, Overview, MediaType string // CollectionType: "" renders as grid in Wholphin; "movies"/"tvshows" enables tabs/search
	SeriesName                          string
	ImageTags                           map[string]string
	BackdropImageTags                   []string
	UserData                            *UserData
	MediaSources                        []MediaSource
	IndexNumber, ParentIndexNumber      int
	SeriesPrimaryImageTag               string              `json:",omitempty"`
	ProductionYear                      int                 `json:",omitempty"`
	PremiereDate                        string              `json:",omitempty"`
	RunTimeTicks                        int64               `json:",omitempty"`
	CommunityRating                     float64             `json:",omitempty"`
	OriginalTitle, Status, EndDate      string              `json:",omitempty"`
	Taglines                            []string            `json:",omitempty"`
	RemoteTrailers                      []map[string]string `json:",omitempty"`
	ProviderIds                         map[string]string   `json:",omitempty"`
}

type UserData struct {
	PlaybackPositionTicks int64
	PlayCount             int
	IsFavorite, Played    bool
	Key, ItemId           string `json:",omitempty"`
	LastPlayedDate        string `json:",omitempty"`
}

type MediaSource struct {
	Id, Protocol, Type, Container, TranscodingSubProtocol string
	SupportsDirectPlay, SupportsDirectStream              bool
	TranscodingUrl                                        string `json:",omitempty"`
	IsRemote, ReadAtNativeFramerate, IgnoreDts, IgnoreIndex, GenPtsInput, SupportsTranscoding,
	IsInfiniteStream, RequiresOpening, RequiresClosing, RequiresLooping, SupportsProbing,
	HasSegments bool
	MediaStreams []any
}

type Segment struct {
	Id, ItemId, Type     string
	StartTicks, EndTicks int64
}

func New(s *Server) *Server {
	s.ID, s.Name = cmp.Or(s.ID, "00000000000000000000000000000001"), cmp.Or(s.Name, "jellyfin")
	s.ServeMux = http.NewServeMux()
	s.ServeMux.Handle("/", s.routes())
	return s
}

func Window[T any](r *http.Request, xs []T) ([]T, int) {
	q := r.URL.Query()
	start, limit := min(max(atoi(q.Get("startIndex")), 0), len(xs)), atoi(q.Get("limit"))
	if xs = xs[start:]; limit > 0 {
		xs = xs[:min(limit, len(xs))]
	}
	return xs, start
}

func Page(r *http.Request, xs []Item) List {
	items, start := Window(r, xs)
	return List{Items: append([]Item{}, items...), TotalRecordCount: len(xs), StartIndex: start}
}

func (s *Server) hydrate(r *http.Request, xs []Item) []Item {
	c, _ := web.AuthSubject[Claim](r.Context())
	out := make([]Item, len(xs))
	for i, x := range xs {
		x.ServerId = cmp.Or(x.ServerId, s.ID)
		if x.UserData == nil && x.Id != "" && s.Store != nil {
			d := s.Store.Get(c.User, x.Id)
			d.Key, d.ItemId = x.Id, x.Id
			x.UserData = &d
		}
		if len(x.MediaSources) > 0 {
			x.MediaSources = slices.Clone(x.MediaSources)
			for j := range x.MediaSources {
				x.MediaSources[j].Id = s.Auth.Sign(Claim{User: c.User, Kind: "stream", Val: x.Id + "|" + x.MediaSources[j].Id}, time.Time{})
			}
		}
		out[i] = x
	}
	return out
}

func (s *Server) routes() http.Handler {
	public, m := http.NewServeMux(), http.NewServeMux()
	userDTO := func(name string) map[string]any {
		id := md5.Sum([]byte(name))
		return map[string]any{
			"Id": hex.EncodeToString(id[:]), "Name": name, "ServerId": s.ID,
			"HasPassword": true, "HasConfiguredPassword": true, "HasConfiguredEasyPassword": false,
		}
	}
	for p, v := range map[string]any{
		"GET /system/info/public": map[string]any{
			"Id": s.ID, "ServerName": s.Name, "Version": "10.11.11",
			"ProductName": "Jellyfin Server", "StartupWizardCompleted": true,
		},
		"GET /quickconnect/enabled": false,
		"GET /users/public":         []any{},
		"GET /localization/cultures": []map[string]any{
			{"Name": "en", "DisplayName": "English", "TwoLetterISOLanguageName": "en",
				"ThreeLetterISOLanguageName": "eng", "ThreeLetterISOLanguageNames": []string{"eng"}},
			{"Name": "de", "DisplayName": "Deutsch", "TwoLetterISOLanguageName": "de",
				"ThreeLetterISOLanguageName": "deu", "ThreeLetterISOLanguageNames": []string{"deu", "ger"}},
		},
		"GET /displaypreferences/{id}": map[string]any{
			"RememberIndexing": false, "PrimaryImageHeight": 0, "PrimaryImageWidth": 0,
			"CustomPrefs": map[string]string{}, "ScrollDirection": "Horizontal",
			"ShowBackdrop": true, "RememberSorting": false, "SortOrder": "Ascending", "ShowSidebar": false,
		},
		"GET /items/{id}/specialfeatures": []Item{},
		"GET /items/{id}/themesongs": map[string]any{
			"Items": []Item{}, "TotalRecordCount": 0, "StartIndex": 0, "OwnerId": "00000000000000000000000000000000",
		},
	} {
		public.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, v) })
	}
	public.HandleFunc("POST /users/authenticatebyname", func(w http.ResponseWriter, r *http.Request) {
		v := struct{ Username, Pw string }{}
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&v)
		s.loginMu.Lock()
		defer s.loginMu.Unlock()
		if err != nil || v.Username == "" || s.Login == nil || !s.Login(v.Username, v.Pw) {
			time.Sleep(time.Second)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{
			"User": userDTO(v.Username), "AccessToken": s.Auth.Sign(Claim{User: v.Username}, time.Time{}), "ServerId": s.ID,
		})
	})
	public.HandleFunc("GET /items/{id}/images/{t...}", func(w http.ResponseWriter, r *http.Request) {
		kind, _, _ := strings.Cut(r.PathValue("t"), "/")
		s.Catalog.Image(w, r, normID(r.PathValue("id")), kind, r.URL.Query().Get("tag"))
	})
	public.HandleFunc("GET /videos/{id}/{file}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.Auth.Verify(r.URL.Query().Get("mediaSourceId"))
		if !ok || c.Kind != "stream" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		itemID, srcID, _ := strings.Cut(c.Val, "|")
		rs, ct, err := s.Catalog.Open(r.WithContext(web.WithAuthSubject(r.Context(), c)), itemID, srcID)
		if err != nil {
			log.Printf("jellyfin stream %s %s: %v", c.User, itemID, err)
			http.NotFound(w, r)
			return
		}
		if cl, ok := rs.(io.Closer); ok {
			defer cl.Close()
		}
		// Set Content-Type explicitly so http.ServeContent doesn't sniff offset 0 on range requests.
		w.Header().Set("Content-Type", cmp.Or(ct, "video/x-matroska"))
		http.ServeContent(w, r, r.PathValue("id")+".mkv", time.Time{}, rs)
	})
	public.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, rest, _ := strings.Cut(r.Header.Get("Authorization"), `Token="`)
		token, _, _ := strings.Cut(rest, `"`)
		if c, ok := s.Auth.Verify(token); !ok || c.User == "" || c.Kind != "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		} else {
			m.ServeHTTP(w, r.WithContext(web.WithAuthSubject(r.Context(), c)))
		}
	})

	list := func(f func(*http.Request) []Item) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { writeJSON(w, Page(r, s.hydrate(r, f(r)))) }
	}
	user := func(r *http.Request) string { c, _ := web.AuthSubject[Claim](r.Context()); return c.User }
	items := func(r *http.Request) List {
		l := s.Catalog.Items(r)
		l.Items = s.hydrate(r, append([]Item{}, l.Items...))
		return l
	}
	toggle := func(set func(*UserData, bool)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			u, id, on, out := user(r), normID(r.PathValue("id")), r.Method == "POST", UserData{}
			if err := s.Store.Update(u, id, func(d *UserData) { set(d, on); out = *d }); err != nil {
				log.Printf("jellyfin user data: %v", err)
			}
			out.Key, out.ItemId = id, id
			writeJSON(w, out)
		}
	}
	fav := toggle(func(d *UserData, on bool) { d.IsFavorite = on })
	played := toggle(func(d *UserData, on bool) { d.Played, d.PlaybackPositionTicks = on, 0 })
	resume := list(func(r *http.Request) []Item {
		return s.Catalog.ByIDs(r, s.Store.List(user(r), func(d UserData) bool {
			return d.PlaybackPositionTicks > int64(time.Minute/100)
		}))
	})
	report := func(w http.ResponseWriter, r *http.Request) {
		v := struct {
			ItemId        string
			PositionTicks int64
		}{}
		if id := r.PathValue("id"); id != "" {
			v.ItemId, v.PositionTicks = id, int64(atoi(r.URL.Query().Get("positionTicks")))
		} else if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&v) != nil {
			http.Error(w, "invalid playback report", http.StatusBadRequest)
			return
		}
		id, dur := normID(v.ItemId), int64(0)
		if xs := s.Catalog.ByIDs(r, []string{id}); len(xs) > 0 {
			dur = xs[0].RunTimeTicks
		}
		// Mark played at 80% completion.
		ended := dur > 0 && v.PositionTicks >= dur*4/5
		if err := s.Store.Update(user(r), id, func(d *UserData) {
			d.PlaybackPositionTicks, d.LastPlayedDate = v.PositionTicks, time.Now().UTC().Format(time.RFC3339)
			if ended {
				d.Played, d.PlayCount, d.PlaybackPositionTicks = true, 1, 0
			}
		}); err != nil {
			http.Error(w, "failed to save playback", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}

	m.HandleFunc("GET /userviews", list(s.Catalog.Libraries))
	m.HandleFunc("GET /users/me", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, userDTO(user(r))) })
	m.HandleFunc("GET /items", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, items(r)) })
	m.HandleFunc("GET /items/latest", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("parentId") == "" {
			writeJSON(w, []Item{})
		} else {
			writeJSON(w, items(r).Items)
		}
	})
	m.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		if xs := s.Catalog.ByIDs(r, []string{normID(r.PathValue("id"))}); len(xs) == 0 {
			http.NotFound(w, r)
		} else {
			writeJSON(w, s.hydrate(r, xs[:1])[0])
		}
	})
	m.HandleFunc("GET /items/{id}/similar", list(func(r *http.Request) []Item {
		return s.Catalog.Similar(r, normID(r.PathValue("id")))
	}))
	m.HandleFunc("GET /items/suggestions", list(func(*http.Request) []Item { return nil }))
	m.HandleFunc("GET /items/resume", resume)
	m.HandleFunc("GET /useritems/resume", resume)
	m.HandleFunc("POST /userfavoriteitems/{id}", fav)
	m.HandleFunc("DELETE /userfavoriteitems/{id}", fav)
	m.HandleFunc("POST /userplayeditems/{id}", played)
	m.HandleFunc("DELETE /userplayeditems/{id}", played)
	m.HandleFunc("POST /sessions/playing/progress", report)
	m.HandleFunc("POST /sessions/playing/stopped", report)
	m.HandleFunc("POST /userplayingitems/{id}/progress", report)
	m.HandleFunc("DELETE /userplayingitems/{id}", report)
	m.HandleFunc("GET /shows/nextup", list(func(r *http.Request) []Item {
		return s.Catalog.NextUp(r, normID(r.URL.Query().Get("seriesId")))
	}))
	m.HandleFunc("GET /shows/{id}/seasons", list(func(r *http.Request) []Item {
		return s.Catalog.Children(r, normID(r.PathValue("id")))
	}))
	m.HandleFunc("GET /shows/{id}/episodes", list(func(r *http.Request) []Item {
		q, startID := r.URL.Query(), normID(r.URL.Query().Get("startItemId"))
		xs := s.Catalog.Children(r, cmp.Or(normID(q.Get("seasonId")), normID(r.PathValue("id"))))
		// Findroid v0.7.0 plays index 0 of the returned queue, so slice from startItemId.
		if i := slices.IndexFunc(xs, func(x Item) bool { return startID != "" && x.Id == startID }); i > 0 {
			xs = xs[i:]
		}
		return xs
	}))
	m.HandleFunc("POST /items/{id}/playbackinfo", func(w http.ResponseWriter, r *http.Request) {
		id, u := normID(r.PathValue("id")), user(r)
		req := struct {
			MediaSourceId    string
			EnableDirectPlay *bool
		}{}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			log.Printf("jellyfin playbackinfo %s: %v", id, err)
		}
		srcID := ""
		if c, ok := s.Auth.Verify(req.MediaSourceId); ok && c.Kind == "stream" {
			_, srcID, _ = strings.Cut(c.Val, "|")
		}
		srcs, err := s.Catalog.PlaybackInfo(r, id, srcID)
		if err != nil {
			// Return NoCompatibleStream and skip LastPlayedDate so clients don't play a 404 stream.
			log.Printf("jellyfin playbackinfo %s: %v", id, err)
			writeJSON(w, map[string]any{"MediaSources": []any{}, "ErrorCode": "NoCompatibleStream"})
			return
		}
		if srcs == nil {
			srcs = []MediaSource{{
				Protocol: "File", Type: "Default", Container: "mkv",
				TranscodingSubProtocol: "http", SupportsDirectPlay: true, SupportsDirectStream: true,
			}}
		} else if len(srcs) == 0 {
			writeJSON(w, map[string]any{"MediaSources": []any{}})
			return
		}
		if err := s.Store.Update(u, id, func(d *UserData) {
			d.LastPlayedDate = time.Now().UTC().Format(time.RFC3339)
		}); err != nil {
			log.Printf("jellyfin user data: %v", err)
		}
		srcs = slices.Clone(srcs)
		for i := range srcs {
			srcs[i].Id = s.Auth.Sign(Claim{User: u, Kind: "stream", Val: id + "|" + srcs[i].Id}, time.Time{})
			if req.EnableDirectPlay != nil && !*req.EnableDirectPlay {
				// Clients with direct play disabled expect a TranscodingUrl pointing to the stream.
				srcs[i].SupportsDirectPlay = false
				srcs[i].TranscodingUrl = "/videos/" + r.PathValue("id") + "/stream?mediaSourceId=" + srcs[i].Id
			}
		}
		writeJSON(w, map[string]any{"MediaSources": srcs, "PlaySessionId": s.Name})
	})
	// Wholphin renders skip intro/recap/outro buttons from /mediasegments/{id}.
	m.HandleFunc("GET /mediasegments/{id}", func(w http.ResponseWriter, r *http.Request) {
		xs := s.Catalog.Segments(r, normID(r.PathValue("id")))
		writeJSON(w, map[string]any{"Items": append([]Segment{}, xs...), "TotalRecordCount": len(xs), "StartIndex": 0})
	})
	m.HandleFunc("GET /", list(func(*http.Request) []Item { return nil }))
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.ToLower(r.URL.Path)
		// Older clients (Findroid v0.7.0) prefix item/user routes with /users/{uid}/.
		if rest, ok := strings.CutPrefix(r.URL.Path, "/users/"); ok {
			if _, rest, ok := strings.Cut(rest, "/"); ok && strings.HasPrefix(rest, "items") {
				r.URL.Path = "/" + rest
			} else if ok {
				r.URL.Path = "/user" + rest
			}
		}
		public.ServeHTTP(w, r)
	})
}

func normID(s string) string { return strings.ReplaceAll(s, "-", "") }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("jellyfin write: %v", err)
	}
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
