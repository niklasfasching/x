package server

import (
	"bufio"
	"cmp"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/niklasfasching/x/systemd"
)

type responseWriter struct {
	status   int
	count    int
	errPaths map[int]string
	req      *http.Request
	http.ResponseWriter
}

var _ http.Hijacker = (*responseWriter)(nil)

var ipv4Mask = net.CIDRMask(16, 32)  // 255.255.0.0
var ipv6Mask = net.CIDRMask(56, 128) // ffff:ffff:ffff:ff00::
var commonLogFormat = `{{ .remote }} - {{ .userAgent }} [{{ .timestamp }}] "{{ .method }} {{ .host }}{{ .url }} {{ .proto }}" {{ .status }} {{ .size }}`

func LogHandler(next http.Handler, format, prefix string, fields map[string]string,
	errPaths map[int]string) (http.Handler, error) {
	fmt, err := newLogFormatter(format)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw, timestamp := &responseWriter{ResponseWriter: w, req: r, errPaths: errPaths}, time.Now()
		next.ServeHTTP(rw, r)
		entryFields := map[string]string{
			prefix:                  "1",
			prefix + "_STATUS":      strconv.Itoa(cmp.Or(rw.status, http.StatusOK)),
			prefix + "_DURATION_US": strconv.FormatInt(time.Since(timestamp).Microseconds(), 10),
		}
		maps.Copy(entryFields, fields)
		err := systemd.JournalLog(fmt(map[string]any{
			"remote":    maskIP(r.RemoteAddr),
			"userAgent": r.UserAgent(),
			"timestamp": timestamp.Format(time.RFC3339),
			"proto":     r.Proto,
			"method":    r.Method,
			"host":      r.Host,
			"url":       r.URL.EscapedPath(),
			"status":    cmp.Or(rw.status, http.StatusOK),
			"size":      rw.count,
		}), "6", entryFields)
		if err != nil {
			log.Printf("journal log failed: %s", err)
		}
	}), nil
}

func StaticHandler(root string) (http.Handler, error) {
	return http.FileServer(&FilterFS{FileSystem: http.FileSystem(http.Dir(root))}), nil
}

func ProxyHandler(uri string) (http.Handler, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return nil, err
	}
	return &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(u)
		r.Out.Host = r.In.Host
		r.SetXForwarded()
	}}, nil
}

func HeaderHandler(next http.Handler, headers map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		next.ServeHTTP(w, r)
	})
}

func (r *responseWriter) Write(bytes []byte) (count int, err error) {
	if r.status == 0 {
		r.WriteHeader(http.StatusOK)
	}
	count, err = r.ResponseWriter.Write(bytes)
	r.count += count
	return count, err
}

func (r *responseWriter) Hijack() (c net.Conn, b *bufio.ReadWriter, err error) {
	c, b, err = http.NewResponseController(r.ResponseWriter).Hijack()
	if err == nil && r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return c, b, err
}

func (r *responseWriter) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *responseWriter) Flush() {
	if r.status == 0 {
		r.WriteHeader(http.StatusOK)
	}
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *responseWriter) WriteHeader(status int) {
	if r.status != 0 {
		return
	}
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		r.ResponseWriter.WriteHeader(status)
		return
	}
	errPath, ok := r.errPaths[status]
	if !ok {
		errPath = r.errPaths[0]
	}
	if errPath == "" {
		r.ResponseWriter.WriteHeader(status)
	} else {
		status = http.StatusTemporaryRedirect
		http.Redirect(r.ResponseWriter, r.req, errPath, status)
	}
	r.status = status
}

func newLogFormatter(format string) (func(any) string, error) {
	logTemplate, err := template.New("logFormat").Parse(cmp.Or(format, commonLogFormat))
	return func(data any) string {
		s := &strings.Builder{}
		if err := logTemplate.Execute(s, data); err != nil {
			panic(err)
		}
		return s.String()
	}, err
}

func maskIP(remoteAddress string) string {
	host, _, err := net.SplitHostPort(remoteAddress)
	if err != nil {
		return "-"
	}
	ip := net.ParseIP(host)
	if ip.To4() != nil {
		return ip.Mask(ipv4Mask).String()
	}
	return ip.Mask(ipv6Mask).String()
}
