package server

import (
	"context"
	"crypto/subtle"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/niklasfasching/x/container"
	"github.com/niklasfasching/x/util"
	"golang.org/x/sync/singleflight"
)

type Tunnel struct{ Secret, Host string }

func (t *Tunnel) Handler(l net.Listener) http.HandlerFunc {
	clients := make(chan net.Conn)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				log.Println("tunnel:", err)
				time.Sleep(time.Second)
				continue
			}
			go func() {
				select {
				case clients <- conn:
				case <-time.After(10 * time.Second):
					conn.Close()
				}
			}()
		}
	}()
	return func(w http.ResponseWriter, r *http.Request) {
		auth, want := []byte(r.Header.Get("Authorization")), []byte("Bearer "+t.Secret)
		if r.TLS == nil || subtle.ConstantTimeCompare(auth, want) != 1 {
			http.NotFound(w, r)
			return
		}
		select {
		case client := <-clients:
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			w.Header().Set("X-Real-IP", host)
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "tunnel")
			w.WriteHeader(http.StatusSwitchingProtocols)
			if conn, _, err := http.NewResponseController(w).Hijack(); err != nil {
				client.Close()
			} else {
				container.ProxyConn(client, conn)
			}
		case <-r.Context().Done():
		}
	}
}

func (t *Tunnel) Dial(path string) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	self := &atomic.Value{}
	go (&http.Server{
		Handler:           tunnelProxy(self),
		ReadHeaderTimeout: 2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}).Serve(l)
	retry, client := singleflight.Group{}, &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp4", addr)
			},
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
	for range 64 {
		go func() {
			for {
				if err := t.connect(client, l.Addr().String(), self, path); err != nil {
					retry.Do("", func() (any, error) {
						log.Println("tunnel:", err)
						time.Sleep(5 * time.Second)
						return nil, nil
					})
				}
			}
		}()
	}
	return nil
}

func (t *Tunnel) connect(client *http.Client, proxyAddr string, self *atomic.Value, path string) error {
	req, err := http.NewRequest(http.MethodGet, "https://"+t.Host+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+t.Secret)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusSwitchingProtocols {
		return fmt.Errorf("tunnel: %s", res.Status)
	}
	self.Store(res.Header.Get("X-Real-IP"))
	local, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		return err
	}
	container.ProxyConn(local, res.Body.(io.ReadWriteCloser))
	return nil
}

func tunnelProxy(self *atomic.Value) http.Handler {
	dial := util.NewPublicDialer(&net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, addr string, _ syscall.RawConn) error {
			if host, _, _ := net.SplitHostPort(addr); host == self.Load() {
				return fmt.Errorf("proxy: destination denied: %s", addr)
			}
			return nil
		},
	})
	return container.NewProxy(func(ctx context.Context, network, addr string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(addr)
		if err != nil || port != "80" && port != "443" {
			return nil, fmt.Errorf("proxy: destination denied: %s", addr)
		}
		log.Println("tunnel:", addr)
		return dial(ctx, "tcp4", addr)
	})
}
