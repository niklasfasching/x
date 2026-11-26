package container

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"
)

type proxyKey struct{}

func ServeUnix(ctx context.Context, path string, h http.Handler) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	go func() {
		s := http.Server{Handler: h, BaseContext: func(net.Listener) context.Context { return ctx }}
		if err := s.Serve(l); err != nil && !errors.Is(err, net.ErrClosed) {
			log.Printf("http.Serve: %v", err)
		}
	}()
	return nil
}

func WithHostProxy(ctx context.Context, handlers map[string]http.Handler) context.Context {
	m, _ := ctx.Value(proxyKey{}).(map[string]http.Handler)
	m2 := make(map[string]http.Handler, len(m)+len(handlers))
	maps.Copy(m2, m)
	maps.Copy(m2, handlers)
	return context.WithValue(ctx, proxyKey{}, m2)
}

func NewProxy(dial func(context.Context, string, string) (net.Conn, error)) http.Handler {
	p := &httputil.ReverseProxy{
		Director:  func(r *http.Request) {},
		Transport: &http.Transport{DialContext: dial},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m, _ := r.Context().Value(proxyKey{}).(map[string]http.Handler)
		host, _, _ := net.SplitHostPort(r.Host)
		if h := m[cmp.Or(host, r.Host)]; h != nil {
			h.ServeHTTP(w, r)
			return
		} else if r.Method != http.MethodConnect {
			p.ServeHTTP(w, r)
			return
		}
		conn, err := dial(r.Context(), "tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		client, _, _ := w.(http.Hijacker).Hijack()
		ProxyConn(client, conn)
	})
}

func Tunnel(ctx context.Context, tcpAddr, sockPath string) error {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", tcpAddr)
	if err != nil {
		return fmt.Errorf("listen tcp %q: %w", tcpAddr, err)
	}
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	go tunnel(l, sockPath)
	return nil
}

func tunnel(l net.Listener, sockPath string) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			sock, err := net.Dial("unix", sockPath)
			if err != nil {
				conn.Close()
				return
			}
			ProxyConn(conn, sock)
		}()
	}
}

func LoopbackUp() error {
	// Equivalent to `ip link set lo up`.
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return fmt.Errorf("loopback up: socket: %w", err)
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return fmt.Errorf("loopback up: ifreq: %w", err)
	}
	ifr.SetUint16(unix.IFF_UP)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		return fmt.Errorf("loopback up: ioctl: %w", err)
	}
	return nil
}

func ProxyConn(a, b io.ReadWriteCloser) {
	go func() { defer a.Close(); defer b.Close(); io.Copy(a, b) }()
	defer a.Close()
	defer b.Close()
	io.Copy(b, a)
}

func NewGitHubProxyHandler(token string, allowPushRef *regexp.Regexp) http.Handler {
	auth := ""
	if token != "" {
		auth = "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	}
	p := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "https", "github.com", "github.com"
		if auth != "" {
			r.Out.Header.Set("Authorization", auth)
		}
	}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
		case strings.HasSuffix(r.URL.Path, "/git-upload-pack"):
		case strings.HasSuffix(r.URL.Path, "/git-receive-pack"):
			if err := checkPushRefs(r, allowPushRef); err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
		default:
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		p.ServeHTTP(w, r)
	})
}

func checkPushRefs(r *http.Request, re *regexp.Regexp) error {
	if re == nil {
		return nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	body := raw
	if r.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		if body, err = io.ReadAll(zr); err != nil {
			return err
		}
	}
	refLineRE := regexp.MustCompile(`[0-9a-f]+ [0-9a-f]+ (refs/[^\x00\n]+)`)
	for _, m := range refLineRE.FindAllSubmatch(body, -1) {
		if !re.Match(m[1]) {
			return fmt.Errorf("push to %s not allowed", m[1])
		}
	}
	return nil
}
