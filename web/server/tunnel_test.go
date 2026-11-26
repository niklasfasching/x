package server

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTunnelProxyRestrictions(t *testing.T) {
	self := &atomic.Value{}
	self.Store("8.8.8.8")
	h := tunnelProxy(self)
	for _, method := range []string{http.MethodGet, http.MethodConnect} {
		for _, addr := range []string{
			"127.0.0.1:80",
			"192.168.1.1:443",
			"100.64.0.1:443",
			"[::1]:80",
			"8.8.8.8:22",
			"8.8.8.8:443",
		} {
			t.Run(method+"/"+addr, func(t *testing.T) {
				target := "http://" + addr + "/"
				if method == http.MethodConnect {
					target = addr
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest(method, target, nil))
				if w.Code != http.StatusBadGateway {
					t.Fatalf("status = %d", w.Code)
				}
			})
		}
	}
}

func TestTunnelHTTPUpgrade(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	remote := httptest.NewUnstartedServer(nil)
	tunnel := &Tunnel{Secret: "secret", Host: remote.Listener.Addr().String()}
	remote.Config.Handler = tunnel.Handler(l)
	remote.StartTLS()
	defer remote.Close()
	req, _ := http.NewRequest(http.MethodGet, remote.URL, nil)
	req.Header.Set("Authorization", "Bearer wrong")
	if res, err := remote.Client().Do(req); err != nil {
		t.Fatal(err)
	} else if res.Body.Close(); res.StatusCode != http.StatusNotFound {
		t.Fatal(res.Status)
	}
	local := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "forwarded") }))
	defer local.Close()
	done, self := make(chan error, 1), &atomic.Value{}
	go func() {
		done <- tunnel.connect(remote.Client(), strings.TrimPrefix(local.URL, "http://"), self, "/tunnel")
	}()
	browser, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	browser.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprint(browser,
		"GET http://example.org/ HTTP/1.1\r\nHost: example.org\r\nConnection: close\r\n\r\n")
	res, err := http.ReadResponse(bufio.NewReader(browser), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || string(body) != "forwarded" {
		t.Fatalf("body=%q err=%v", body, err)
	}
	select {
	case err := <-done:
		if err != nil || self.Load() != "127.0.0.1" {
			t.Fatal(err, self.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tunnel did not close")
	}
}
