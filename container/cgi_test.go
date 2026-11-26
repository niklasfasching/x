package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type cgiLambda struct{ args []string }

func (*cgiLambda) Build(context.Context, string, io.Writer, io.Writer, ...string) ([]string, error) {
	return nil, nil
}
func (*cgiLambda) Run(context.Context, io.Reader, io.Writer, io.Writer, ...string) error {
	return fmt.Errorf("unexpected Run")
}
func (l *cgiLambda) Exec(_ context.Context, stdin io.Reader, stdout, _ io.Writer, args ...string) error {
	l.args = args
	body, _ := io.ReadAll(stdin)
	fmt.Fprintf(stdout, "Status: 201 Created\r\nContent-Type: text/plain\r\n\r\n%s", body)
	return nil
}

func TestServeCGI(t *testing.T) {
	l, w := &cgiLambda{}, httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/hello?q=x", strings.NewReader("hello"))
	r.Header.Set("X-Test", "yes")
	if err := ServeCGI(l, w, r, "uv", "run", "main.py"); err != nil {
		t.Fatal(err)
	} else if w.Code != 201 || w.Body.String() != "hello" || w.Header().Get("Content-Type") != "text/plain" {
		t.Fatalf("response: %d %q %v", w.Code, w.Body, w.Header())
	}
	for _, want := range []string{"PATH_INFO=/api/hello", "QUERY_STRING=q=x", "HTTP_X_TEST=yes", "uv", "main.py"} {
		if !slices.Contains(l.args, want) {
			t.Fatalf("missing %q in %q", want, l.args)
		}
	}
}

type largeCGILambda struct{}

func (*largeCGILambda) Build(context.Context, string, io.Writer, io.Writer, ...string) ([]string, error) {
	return nil, nil
}
func (*largeCGILambda) Run(context.Context, io.Reader, io.Writer, io.Writer, ...string) error {
	return fmt.Errorf("unexpected Run")
}
func (*largeCGILambda) Exec(_ context.Context, _ io.Reader, stdout, _ io.Writer, _ ...string) error {
	_, err := io.WriteString(stdout, "Content-Type: text/plain\r\n\r\n"+strings.Repeat("x", 11<<20))
	return err
}

func TestServeCGIOutputLimit(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api", nil)
	if err := ServeCGI(&largeCGILambda{}, w, r); !errors.Is(err, ErrCGIOutputTooLarge) {
		t.Fatalf("error: %v", err)
	} else if w.Body.Len() != 0 {
		t.Fatalf("wrote partial CGI response: %q", w.Body)
	}
}
