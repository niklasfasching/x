package web

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Auth[T any] struct {
	PublicKey  ed25519.PublicKey
	PrivateKey ed25519.PrivateKey
}

type WellKnownAuth[T any] struct {
	Auth       *Auth[T]
	Issuer     *Auth[any]
	MetaURL    string
	Users      map[string]T
	Cookie     *http.Cookie
	TenantRoot string
}

func (a *WellKnownAuth[T]) Lookup(name string) (T, bool) {
	v, ok := a.Users[name]
	return v, ok
}

type authCtxKey struct{}

func NewAuth[T any](secret string) *Auth[T] {
	public, private := KeyPair(secret)
	return &Auth[T]{public, private}
}

func (a *Auth[T]) WithAuth(next http.Handler, k string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, isCookie := cmp.Or(r.Header.Get("x-"+k), r.URL.Query().Get(k)), false
		if c, err := r.Cookie(k); err == nil {
			v, isCookie = c.Value, true
		}
		if t, ok := a.Verify(v); ok {
			r = r.WithContext(context.WithValue(r.Context(), authCtxKey{}, t))
		} else if v != "" && isCookie {
			w.Header().Set("Clear-Site-Data", `"cookies"`)
		}
		next.ServeHTTP(w, r)
	})
}

func (a *Auth[T]) Subject(r *http.Request) (T, bool) {
	return AuthSubject[T](r.Context())
}

func (a *Auth[T]) Sign(v T, exp time.Time) string {
	return a.sign(v, exp)
}

func (a *Auth[T]) Verify(v string) (T, bool) {
	t := new(T)
	if !a.verify(v, t) {
		return *t, false
	}
	return *t, true
}

func (a *Auth[T]) SignBytes(body []byte) string {
	return hex.EncodeToString(ed25519.Sign(a.PrivateKey, body))
}

func (a *Auth[T]) VerifyBytes(body []byte, signature string) bool {
	sig, err := hex.DecodeString(signature)
	return err == nil && ed25519.Verify(a.PublicKey, body, sig)
}

func Sign[T any](a *Auth[T], v any, exp time.Time) string {
	return a.sign(v, exp)
}

func Verify[T, V any](a *Auth[T], s string, v V) (V, bool) {
	if !a.verify(s, &v) {
		return v, false
	}
	return v, true
}

func (a *Auth[T]) VerifyClaim(v string) (map[string]any, bool) {
	m := map[string]any{}
	if !a.verify(v, &m) {
		return nil, false
	}
	return m, true
}

func (a *Auth[T]) Inspect(v string) (any, bool) {
	x := any(nil)
	return x, a.verify(v, &x)
}

func (a *Auth[T]) sign(v any, exp time.Time) string {
	m := map[string]json.RawMessage{}
	if bs, err := json.Marshal(v); err != nil {
		panic(fmt.Errorf("auth: sign:%w", err))
	} else if err := json.Unmarshal(bs, &m); err != nil {
		panic(fmt.Errorf("auth: sign:%w", err))
	} else if !exp.IsZero() {
		if m["exp"], err = json.Marshal(exp.Unix()); err != nil {
			panic(fmt.Errorf("auth: sign:%w", err))
		}
	}
	bs, err := json.Marshal(m)
	if err != nil {
		panic(fmt.Errorf("auth: sign:%w", err))
	}
	return fmt.Sprintf("PAT_%s.%x", base64.RawURLEncoding.EncodeToString(bs), ed25519.Sign(a.PrivateKey, bs))
}

func (a *Auth[T]) verify(v string, dst any) bool {
	v, isToken := strings.CutPrefix(v, "PAT_")
	msg, sig, hasSig := strings.Cut(v, ".")
	if !isToken || !hasSig {
		return false
	}
	bs, err := base64.RawURLEncoding.DecodeString(msg)
	if err != nil {
		return false
	} else if actual, err := hex.DecodeString(sig); err != nil {
		return false
	} else if !ed25519.Verify(a.PublicKey, bs, actual) {
		return false
	} else if t := struct{ Exp int64 }{}; json.Unmarshal(bs, &t) != nil || (t.Exp != 0 && time.Now().Unix() > t.Exp) {
		return false
	}
	return json.Unmarshal(bs, dst) == nil
}

func AuthSubject[T any](ctx context.Context) (T, bool) {
	v, ok := ctx.Value(authCtxKey{}).(T)
	return v, ok
}

func WithAuthSubject[T any](ctx context.Context, v T) context.Context {
	return context.WithValue(ctx, authCtxKey{}, v)
}

func KeyPair(secret string) (ed25519.PublicKey, ed25519.PrivateKey) {
	if secret == "" {
		panic(fmt.Errorf("KeyPair: empty secret"))
	}
	seed := sha256.Sum256([]byte(secret))
	privateKey := ed25519.NewKeyFromSeed(seed[:])
	return privateKey.Public().(ed25519.PublicKey), privateKey
}

func WellKnownAuthLogin(metaURL string,
	fn func(http.ResponseWriter, *http.Request, string, string)) (
	http.Handler, *Auth[any], error,
) {
	r, err := http.Get(metaURL)
	if err != nil {
		return nil, nil, err
	}
	defer r.Body.Close()
	meta := struct{ PublicKey, LoginURL string }{}
	if r.StatusCode != 200 {
		return nil, nil, fmt.Errorf("%s: unexpected status: %d", metaURL, r.StatusCode)
	} else if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
		return nil, nil, err
	}
	bs, err := base64.RawURLEncoding.DecodeString(meta.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	issuer := &Auth[any]{PublicKey: bs}
	// __Host- makes the browser reject a Domain attribute, so a sibling subdomain
	// cannot toss a login.state cookie into the shared jar to fix the callback.
	// The prefix requires Secure + Path=/; Firefox honours Secure on http://localhost.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t := r.URL.Query().Get("token"); t != "" {
			v, ok := Verify(issuer, t, struct{ ID, Name, Audience string }{})
			if c, err := r.Cookie("__Host-login.state"); !ok || err != nil ||
				c.Value != r.URL.Query().Get("state") || v.Audience != r.Host {
				http.Error(w, "invalid token", http.StatusBadRequest)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name: "__Host-login.state", MaxAge: -1, Path: "/", Secure: true,
			})
			fn(w, r, v.ID, v.Name)
			return
		} else if r.URL.Query().Get("state") != "" {
			http.Error(w, "missing token", http.StatusBadRequest)
			return
		}
		bs := make([]byte, 32)
		rand.Read(bs)
		nonce, scheme := base64.RawURLEncoding.EncodeToString(bs), "https://"
		if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
			scheme = "http://"
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "__Host-login.state",
			Value:    nonce,
			Path:     "/",
			HttpOnly: true,
			Secure:   true,
			SameSite: http.SameSiteLaxMode,
		})
		http.Redirect(w, r, meta.LoginURL+"?"+url.Values{
			"redirect_uri": {scheme + r.Host + r.URL.Path},
			"state":        {nonce},
		}.Encode(), http.StatusFound)
	}), issuer, nil
}

func (a *WellKnownAuth[T]) Handler(h http.Handler) (http.Handler, error) {
	host, _, _ := net.SplitHostPort(a.TenantRoot)
	a.TenantRoot = cmp.Or(host, a.TenantRoot)
	if a.Cookie == nil {
		a.Cookie = &http.Cookie{
			Name: "token", Path: "/",
			MaxAge:   int((365 * 24 * time.Hour).Seconds()),
			HttpOnly: true, SameSite: http.SameSiteLaxMode,
		}
	}
	login, issuer, err := WellKnownAuthLogin(a.MetaURL,
		func(w http.ResponseWriter, r *http.Request, sub, user string) {
			v, ok := a.Users[user]
			if !ok {
				http.Error(w, fmt.Sprintf("unknown user: %q", user), http.StatusForbidden)
				return
			}
			c := *a.Cookie
			c.Value = a.Auth.Sign(v, time.Now().Add(time.Duration(a.Cookie.MaxAge)*time.Second))
			c.Secure = r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
			http.SetCookie(w, &c)
			http.Redirect(w, r, "/", http.StatusFound)
		})
	if err != nil {
		return nil, err
	}
	a.Issuer = issuer
	mux := http.NewServeMux()
	mux.Handle("/login", login)
	mux.Handle("/", h)
	h = a.Auth.WithAuth(mux, a.Cookie.Name)
	if a.TenantRoot != "" {
		h = isolateTenantCookies(a.TenantRoot, h)
	}
	return h, nil
}

// isolateTenantCookies allows authenticated cross-origin requests from the
// tenant root to its subdomains, but strips cookies on cross-sibling requests
// so eve.example.com cannot act on behalf of alice.example.com.
func isolateTenantCookies(tenantRoot string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin, fetchSite := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
		o, _ := url.Parse(origin)
		if origin != "" && o.Host == tenantRoot {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		} else if origin != "" && fetchSite != "same-origin" {
			if o.Host != r.Host {
				r.Header.Del("Cookie")
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "X-Token, Content-Type")
		}
		if r.Method == "OPTIONS" {
			w.WriteHeader(200)
			return
		}
		h.ServeHTTP(w, r)
	})
}
