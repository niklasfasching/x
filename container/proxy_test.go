package container

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestProxyContextInterception(t *testing.T) {
	called := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		fmt.Fprint(w, "mocked")
	})

	dialer := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return nil, fmt.Errorf("should not be called")
	}

	proxy := NewProxy(dialer)

	t.Run("Interception", func(t *testing.T) {
		req := httptest.NewRequest("GET", "http://app.localhost/hi", nil)
		w := httptest.NewRecorder()

		ctx := WithHostProxy(req.Context(), map[string]http.Handler{
			"app.localhost": handler,
		})

		proxy.ServeHTTP(w, req.WithContext(ctx))

		if !called {
			t.Fatal("handler was not called")
		}
		if w.Body.String() != "mocked" {
			t.Fatalf("got %q, want %q", w.Body.String(), "mocked")
		}
	})

	t.Run("Fallback", func(t *testing.T) {
		called = false
		req := httptest.NewRequest("GET", "http://google.com/hi", nil)
		w := httptest.NewRecorder()

		// This should try to call the dialer and fail
		proxy.ServeHTTP(w, req)

		if w.Code != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d", w.Code)
		}
		if called {
			t.Fatal("mock handler should not have been called")
		}
	})
}

func TestProxyHTTPAndCONNECT(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(fmt.Sprint(secure), func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "forwarded") })
			var target *httptest.Server
			if secure {
				target = httptest.NewTLSServer(handler)
			} else {
				target = httptest.NewServer(handler)
			}
			defer target.Close()
			proxy := httptest.NewServer(NewProxy((&net.Dialer{}).DialContext))
			defer proxy.Close()
			proxyURL, _ := url.Parse(proxy.URL)
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
			res, err := client.Get(target.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil || string(body) != "forwarded" {
				t.Fatalf("body = %q, err = %v", body, err)
			}
		})
	}
}
