package web

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/niklasfasching/x/snap"
)

func TestAuthSignVerify(t *testing.T) {
	publicKey, privateKey := KeyPair("secret")
	type claims struct {
		User string `json:"user"`
	}
	a, u := &Auth[claims]{PublicKey: publicKey, PrivateKey: privateKey}, claims{"user-123"}
	t.Run("accept valid", func(t *testing.T) {
		v, ok := a.Verify(a.Sign(u, time.Now().Add(time.Hour)))
		if !ok || v != u {
			t.Fatalf("verify failed: got (%v, %v), want (%v, true)", v, ok, u)
		}
	})
	t.Run("reject expired", func(t *testing.T) {
		if _, ok := a.Verify(a.Sign(u, time.Now().Add(-time.Hour))); ok {
			t.Fatalf("accepted expired token")
		}
	})
	t.Run("accept never-expiring", func(t *testing.T) {
		tok := a.Sign(u, time.Time{})
		bs, _ := base64.RawURLEncoding.DecodeString(strings.Split(strings.TrimPrefix(tok, "PAT_"), ".")[0])
		if strings.Contains(string(bs), `"exp"`) {
			t.Fatalf("exp present in claim: %s", bs)
		} else if v, ok := a.Verify(tok); !ok || v != u {
			t.Fatalf("verify failed: got (%v, %v), want (%v, true)", v, ok, u)
		}
	})
	t.Run("reject tampered", func(t *testing.T) {
		tok := a.Sign(u, time.Now().Add(time.Hour))
		parts := strings.Split(strings.TrimPrefix(tok, "PAT_"), ".")
		uBase64, sig := parts[0], parts[1]
		bs, _ := base64.RawURLEncoding.DecodeString(uBase64)
		v := struct {
			User string `json:"user"`
			Exp  int64  `json:"exp"`
		}{}
		if err := json.Unmarshal(bs, &v); err != nil {
			t.Fatal(err)
		} else if v.User != u.User {
			t.Fatalf("unexpected token value: %q != %q", v.User, u.User)
		}
		v.User = "tampered-" + v.User
		bs, _ = json.Marshal(v)
		tamperedToken := "PAT_" + base64.RawURLEncoding.EncodeToString(bs) + "." + sig
		if u, ok := a.Verify(tamperedToken); ok {
			t.Fatalf("accepted tampered token: %v", u)
		}
	})
	t.Run("reject malformated", func(t *testing.T) {
		validToken := a.Sign(claims{"user"}, time.Now().Add(time.Hour))
		head, sig, _ := strings.Cut(validToken, ".")
		wrongPublicKey, wrongPrivateKey := KeyPair("wrong")
		tcs := []struct{ name, tok string }{
			{"empty", ""},
			{"no prefix", strings.TrimPrefix(validToken, "PAT_")},
			{"no signature", strings.Split(validToken, ".")[0]},
			{"invalid hex", head + ".zz"},
			{"invalid b64", "PAT_!!." + sig},
			{"invalid json", "PAT_YQ." + sig},
			{"wrong secret", (&Auth[claims]{PublicKey: wrongPublicKey, PrivateKey: wrongPrivateKey}).Sign(claims{"user"}, time.Now().Add(time.Hour))},
		}
		for _, tc := range tcs {
			if v, ok := a.Verify(tc.tok); ok {
				t.Fatalf("accepted invalid token %q: %v", tc.name, v)
			}
		}
	})
}

func TestAuthMiddleware(t *testing.T) {
	publicKey, privateKey := KeyPair("secret")
	type claims struct {
		User string `json:"user"`
	}
	a, k := &Auth[claims]{PublicKey: publicKey, PrivateKey: privateKey}, "token"
	s := snap.New(t)
	run := func(t *testing.T, r *http.Request) *httptest.ResponseRecorder {
		h := a.WithAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v, ok := a.Subject(r)
			s.Snap(t, map[string]any{"v": v.User, "ok": ok})
		}), k)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	t.Run("cookie", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: k, Value: a.Sign(claims{"cookie-user"}, time.Now().Add(time.Hour))})
		run(t, r)
	})
	t.Run("query", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/?"+k+"="+a.Sign(claims{"query-user"}, time.Now().Add(time.Hour)), nil)
		run(t, r)
	})
	t.Run("header", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("x-"+k, a.Sign(claims{"header-user"}, time.Now().Add(time.Hour)))
		run(t, r)
	})
	t.Run("clear on invalid", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: k, Value: "invalid"})
		w := run(t, r)
		if h := w.Header().Get("Clear-Site-Data"); h != `"cookies"` {
			t.Fatalf("missing Clear-Site-Data: %q", h)
		}
	})
}

func TestWellKnownAuthLogin(t *testing.T) {
	kPublicKey, kPrivateKey := KeyPair("k-secret")
	kAuth := &Auth[any]{PublicKey: kPublicKey, PrivateKey: kPrivateKey}
	var meta *httptest.Server
	meta = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{
			"publicKey": base64.RawURLEncoding.EncodeToString(kPublicKey),
			"loginURL":  meta.URL + "/login",
		})
	}))
	defer meta.Close()
	appPublicKey, appPrivateKey := KeyPair("app-secret")
	appAuth := &Auth[struct{ User string }]{PublicKey: appPublicKey, PrivateKey: appPrivateKey}
	login, issuer, err := WellKnownAuthLogin(meta.URL,
		func(w http.ResponseWriter, r *http.Request, sub, user string) {
			http.SetCookie(w, &http.Cookie{
				Name:     "token",
				Value:    appAuth.Sign(struct{ User string }{user}, time.Now().Add(365*24*time.Hour)),
				Path:     "/",
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			})
			http.Redirect(w, r, "/", http.StatusFound)
		})
	if err != nil {
		t.Fatal(err)
	} else if body := []byte("mail"); !issuer.VerifyBytes(body, kAuth.SignBytes(body)) {
		t.Fatal("issuer did not verify k signature")
	}
	h := http.NewServeMux()
	h.Handle("/login", login)
	h.Handle("/", appAuth.WithAuth(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), "token"))
	signLogin := func(sub, user, aud string) string {
		return Sign(kAuth, map[string]any{"id": sub, "name": user, "audience": aud},
			time.Now().Add(time.Hour))
	}
	t.Run("start", func(t *testing.T) {
		r := httptest.NewRequest("GET", "https://app.example.com/login", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusFound {
			t.Fatalf("unexpected status: %d", w.Code)
		}
		c := w.Result().Cookies()
		if len(c) != 1 || c[0].Name != "__Host-login.state" || !c[0].HttpOnly {
			t.Fatalf("unexpected cookies: %#v", c)
		}
		u, err := url.Parse(w.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		metaURL, _ := url.Parse(meta.URL)
		if got := u.Host; got != metaURL.Host {
			t.Fatalf("unexpected redirect host: %q", got)
		}
		if got := u.Query().Get("redirect_uri"); got != "https://app.example.com/login" {
			t.Fatalf("unexpected redirect_uri: %q", got)
		}
		if got := u.Query().Get("state"); got != c[0].Value {
			t.Fatalf("unexpected state: %q", got)
		}
		if got := u.Path; got != metaURL.Path+"/login" {
			t.Fatalf("unexpected login path: %q", got)
		}
	})
	t.Run("pending state does not restart", func(t *testing.T) {
		r := httptest.NewRequest("GET", "https://app.example.com/login?state=abc", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("unexpected status: %d", w.Code)
		}
		if got := w.Header().Get("Location"); got != "" {
			t.Fatalf("unexpected redirect: %q", got)
		}
	})
	t.Run("callback", func(t *testing.T) {
		token := signLogin("7", "alice", "app.example.com")
		r := httptest.NewRequest("GET",
			"https://app.example.com/login?state=nonce&token="+url.QueryEscape(token), nil)
		r.AddCookie(&http.Cookie{Name: "__Host-login.state", Value: "nonce"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusFound {
			t.Fatalf("unexpected status: %d", w.Code)
		}
		cs := w.Result().Cookies()
		if len(cs) != 2 {
			t.Fatalf("unexpected cookies: %#v", cs)
		}
		if cs[0].Name != "__Host-login.state" || cs[0].MaxAge != -1 {
			t.Fatalf("login cookie not cleared: %#v", cs[0])
		}
		if cs[1].Name != "token" {
			t.Fatalf("missing token cookie: %#v", cs[1])
		}
		if v, ok := appAuth.Verify(cs[1].Value); !ok || v.User != "alice" {
			t.Fatalf("unexpected app token: %v %v", v, ok)
		}
	})
	t.Run("callback rejects state and aud mismatches", func(t *testing.T) {
		tcs := []struct{ name, token, state, cookie string }{
			{"wrong state", signLogin("7", "alice", "app.example.com"), "other", "nonce"},
			{"missing cookie", signLogin("7", "alice", "app.example.com"), "nonce", ""},
			{"wrong aud", signLogin("7", "alice", "other.example.com"), "nonce", "nonce"},
			{"expired", Sign(kAuth, map[string]any{
				"id": "7", "name": "alice", "audience": "app.example.com",
			}, time.Now().Add(-time.Hour)), "nonce", "nonce"},
		}
		for _, tc := range tcs {
			r := httptest.NewRequest("GET", "https://app.example.com/login?state="+tc.state+
				"&token="+url.QueryEscape(tc.token), nil)
			if tc.cookie != "" {
				r.AddCookie(&http.Cookie{Name: "__Host-login.state", Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: unexpected status: %d", tc.name, w.Code)
			}
			for _, c := range w.Result().Cookies() {
				if c.Name == "token" {
					t.Fatalf("%s: unexpected token cookie: %#v", tc.name, c)
				}
			}
		}
	})
}

func TestIsolateTenantCookies(t *testing.T) {
	h := isolateTenantCookies("example.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Saw-Cookie", r.Header.Get("Cookie"))
	}))
	tcs := []struct {
		name, origin, fetchSite, wantCookie, wantACAC string
	}{
		{"same-origin", "https://alice.example.com", "same-origin", "token=abc", ""},
		{"root", "https://example.com", "cross-site", "token=abc", "true"},
		{"sibling", "https://eve.example.com", "cross-site", "", ""},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "https://alice.example.com/", nil)
			r.Header.Set("Cookie", "token=abc")
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if got := w.Header().Get("X-Saw-Cookie"); got != tc.wantCookie {
				t.Fatalf("cookie: got %q want %q", got, tc.wantCookie)
			}
			if got := w.Header().Get("Access-Control-Allow-Credentials"); got != tc.wantACAC {
				t.Fatalf("allow-credentials: got %q want %q", got, tc.wantACAC)
			}
		})
	}
	t.Run("OPTIONS short-circuits", func(t *testing.T) {
		r := httptest.NewRequest("OPTIONS", "https://alice.example.com/", nil)
		r.Header.Set("Origin", "https://example.com")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("X-Saw-Cookie") != "" {
			t.Fatalf("OPTIONS not short-circuited: code=%d cookie=%q", w.Code, w.Header().Get("X-Saw-Cookie"))
		}
	})
}

func TestWellKnownAuth(t *testing.T) {
	type User struct{ Name string }
	kPublicKey, kPrivateKey := KeyPair("k-secret")
	kAuth := &Auth[any]{PublicKey: kPublicKey, PrivateKey: kPrivateKey}
	var meta *httptest.Server
	meta = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{
			"publicKey": base64.RawURLEncoding.EncodeToString(kPublicKey),
			"loginURL":  meta.URL + "/login",
		})
	}))
	defer meta.Close()
	appAuth := NewAuth[User]("app-secret")
	build := func(t *testing.T, a WellKnownAuth[User], inner http.Handler) http.Handler {
		a.Auth, a.MetaURL = appAuth, meta.URL
		if inner == nil {
			inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				v, ok := appAuth.Subject(r)
				w.Header().Set("X-Auth-User", v.Name)
				w.Header().Set("X-Auth-Ok", fmt.Sprint(ok))
			})
		}
		h, err := a.Handler(inner)
		if err != nil {
			t.Fatal(err)
		} else if a.Issuer == nil {
			t.Fatal("missing issuer")
		}
		return h
	}
	users := map[string]User{"alice": {Name: "alice"}}
	loginCallback := func(t *testing.T, h http.Handler, host, cookieName string) (*http.Cookie, *httptest.ResponseRecorder) {
		token := Sign(kAuth, map[string]any{
			"id": "7", "name": "alice", "audience": host,
		}, time.Now().Add(time.Hour))
		r := httptest.NewRequest("GET",
			"https://"+host+"/login?state=nonce&token="+url.QueryEscape(token), nil)
		r.AddCookie(&http.Cookie{Name: "__Host-login.state", Value: "nonce"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		for _, c := range w.Result().Cookies() {
			if c.Name == cookieName {
				return c, w
			}
		}
		return nil, w
	}

	t.Run("default cookie when nil", func(t *testing.T) {
		h := build(t, WellKnownAuth[User]{Users: users}, nil)
		c, _ := loginCallback(t, h, "app.example.com", "token")
		if c == nil {
			t.Fatal("no token cookie")
		}
		if c.Path != "/" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Domain != "" {
			t.Fatalf("unexpected default: %#v", c)
		}
		if v, ok := appAuth.Verify(c.Value); !ok || v.Name != "alice" {
			t.Fatalf("unexpected token: %v %v", v, ok)
		}
	})
	t.Run("known user signs app token", func(t *testing.T) {
		h := build(t, WellKnownAuth[User]{Users: users}, nil)
		c, _ := loginCallback(t, h, "app.example.com", "token")
		if c == nil {
			t.Fatal("no token cookie")
		}
		if v, ok := appAuth.Verify(c.Value); !ok || v.Name != "alice" {
			t.Fatalf("unexpected token: %v %v", v, ok)
		}
	})
	t.Run("TenantRoot keeps cookie host-only", func(t *testing.T) {
		h := build(t, WellKnownAuth[User]{TenantRoot: "example.com", Users: users}, nil)
		c, _ := loginCallback(t, h, "app.example.com", "token")
		if c == nil || c.Domain != "" {
			t.Fatalf("unexpected: %#v", c)
		}
	})
	t.Run("custom Cookie passes through", func(t *testing.T) {
		h := build(t, WellKnownAuth[User]{
			Users:  users,
			Cookie: &http.Cookie{Name: "session", Path: "/x", MaxAge: 60, HttpOnly: true, SameSite: http.SameSiteStrictMode},
		}, nil)
		c, _ := loginCallback(t, h, "app.example.com", "session")
		if c == nil || c.Path != "/x" || c.MaxAge != 60 || c.SameSite != http.SameSiteStrictMode {
			t.Fatalf("custom cookie not preserved: %#v", c)
		}
	})
	t.Run("unknown user returns 403", func(t *testing.T) {
		h := build(t, WellKnownAuth[User]{Users: map[string]User{}}, nil)
		_, w := loginCallback(t, h, "app.example.com", "token")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `unknown user: "alice"`) {
			t.Fatalf("expected 403 unknown user: code=%d body=%q", w.Code, w.Body.String())
		}
	})
	t.Run("TenantRoot strips cookie on cross-sibling", func(t *testing.T) {
		h := build(t, WellKnownAuth[User]{TenantRoot: "example.com", Users: users}, nil)
		r := httptest.NewRequest("GET", "https://alice.example.com/", nil)
		r.Header.Set("Origin", "https://eve.example.com")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.AddCookie(&http.Cookie{Name: "token", Value: appAuth.Sign(User{"alice"}, time.Now().Add(time.Hour))})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("X-Auth-Ok"); got != "false" {
			t.Fatalf("auth not stripped on cross-sibling: %q", got)
		}
	})
	t.Run("no TenantRoot: no isolation wrapper", func(t *testing.T) {
		h := build(t, WellKnownAuth[User]{Users: users}, nil)
		r := httptest.NewRequest("GET", "https://app.example.com/", nil)
		r.Header.Set("Origin", "https://eve.example.com")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.AddCookie(&http.Cookie{Name: "token", Value: appAuth.Sign(User{"alice"}, time.Now().Add(time.Hour))})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("X-Auth-User"); got != "alice" {
			t.Fatalf("expected auth (no isolation): %q", got)
		}
	})
}
