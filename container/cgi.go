package container

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

var ErrCGIOutputTooLarge = errors.New("cgi output exceeds limit")

type limitedBuffer struct {
	buf    bytes.Buffer
	limit  int
	strict bool
	cut    bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	want, written := len(p), 0
	if n := b.limit - b.buf.Len(); n > 0 {
		if n > len(p) {
			n = len(p)
		}
		written, _ = b.buf.Write(p[:n])
	}
	if written < want {
		b.cut = true
		if b.strict {
			return written, ErrCGIOutputTooLarge
		}
	}
	return want, nil
}

func (b *limitedBuffer) String() string {
	s := b.buf.String()
	if b.cut {
		s += "\n...[truncated]"
	}
	return s
}

// ServeCGI builds and executes a bounded CGI request.
func ServeCGI(l Lambda, w http.ResponseWriter, r *http.Request, args ...string) error {
	stderr := &limitedBuffer{limit: 64 << 10}
	if _, err := l.Build(r.Context(), "", io.Discard, stderr); err != nil {
		return fmt.Errorf("%w: %s", err, stderr)
	}
	env := []string{
		"REQUEST_METHOD=" + r.Method,
		"SCRIPT_NAME=",
		"PATH_INFO=" + r.URL.Path,
		"QUERY_STRING=" + r.URL.RawQuery,
		"CONTENT_LENGTH=" + fmt.Sprint(r.ContentLength),
		"CONTENT_TYPE=" + r.Header.Get("Content-Type"),
		"SERVER_PROTOCOL=" + r.Proto,
	}
	for k, v := range r.Header {
		env = append(env, "HTTP_"+strings.ReplaceAll(strings.ToUpper(k), "-", "_")+"="+strings.Join(v, ","))
	}

	cmdArgs := []string{"env"}
	cmdArgs = append(cmdArgs, env...)
	cmdArgs = append(cmdArgs, args...)

	stdout := &limitedBuffer{limit: 10 << 20, strict: true}
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
	if err := l.Exec(r.Context(), r.Body, stdout, stderr, cmdArgs...); err != nil {
		return fmt.Errorf("%w: %s", err, stderr)
	}

	br := bufio.NewReader(&stdout.buf)
	status := 200
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			k, v := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			if strings.EqualFold(k, "Status") {
				fmt.Sscanf(v, "%d", &status)
			} else {
				w.Header().Add(k, v)
			}
		}
	}
	w.WriteHeader(status)
	_, err := io.Copy(w, br)
	return err
}
