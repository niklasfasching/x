package container

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
)

type Lambda interface {
	Build(context.Context, string, io.Writer, io.Writer, ...string) ([]string, error)
	Run(context.Context, io.Reader, io.Writer, io.Writer, ...string) error
	Exec(context.Context, io.Reader, io.Writer, io.Writer, ...string) error
}

// TODO: could refactor to streaming with httputil proxy if we exposed lambda out
// as io.reader instead of passing in. or use pipe
func Serve(l Lambda, w http.ResponseWriter, r *http.Request, stderr io.Writer) error {
	rqb, rsb := &bytes.Buffer{}, &bytes.Buffer{}
	if err := r.Write(rqb); err != nil {
		return err
	} else if err := l.Run(r.Context(), rqb, rsb, stderr); err != nil {
		return err
	}
	resp, err := http.ReadResponse(bufio.NewReader(rsb), r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	maps.Copy(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, err = io.Copy(w, resp.Body)
	return err
}

func Listen(h http.Handler) error {
	return Handle(h, os.Stdin, os.Stdout)
}

func Handle(h http.Handler, r io.Reader, w io.Writer) error {
	req, err := http.ReadRequest(bufio.NewReader(r))
	if err != nil {
		return fmt.Errorf("read request: %w", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result().Write(w)
}
