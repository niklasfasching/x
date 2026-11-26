package container

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/niklasfasching/x/soup"
)



func TestRuntimeRun(t *testing.T) {
	dir := t.TempDir()
	ctxDir, layersDir := filepath.Join(dir, "ctx"), filepath.Join(dir, "layers")
	if err := os.MkdirAll(ctxDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctxDir, "main"), []byte(`#!/bin/sh
printf 'HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok'
`), 0755); err != nil {
		t.Fatal(err)
	}
	recipe, err := ParseRecipeString(`
      FROM alpine:latest
      COPY main /main
      CMD /main/main
    `)
	if err != nil {
		t.Fatal(err)
	}
	c := soup.Transport{Cache: &soup.FileCache{Root: "testdata/http"}}.Client()
	l := &Runtime{Builder: Builder{Registry: NewDockerRegistry(c), LayersDir: layersDir}, Recipe: recipe}
	if _, err := l.Build(t.Context(), ctxDir, nil, nil); err != nil {
		t.Fatal(err)
	}
	in := &bytes.Buffer{}
	if err := httptest.NewRequest("GET", "/hi", nil).Write(in); err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	if err := l.Run(t.Context(), in, out, os.Stderr); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(out), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	} else if string(body) != "ok" {
		t.Fatalf("got %q", body)
	}
}

func TestSandbox(t *testing.T) {
	dir := t.TempDir()
	ctxDir, layersDir := filepath.Join(dir, "ctx"), filepath.Join(dir, "layers")
	if err := os.MkdirAll(ctxDir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := ParseString(`
      FROM alpine:latest
      CMD /bin/sh
    `, ctxDir)
	if err != nil {
		t.Fatal(err)
	}
	c := soup.Transport{Cache: &soup.FileCache{Root: "testdata/http"}}.Client()
	b := &Builder{Registry: NewDockerRegistry(c), LayersDir: layersDir}
	img, err := b.Build(t.Context(), f, ctxDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := img.Sandbox(t.Context(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	stdout, stderr, code, err := sb.Exec("/bin/sh", "-c", "echo hello && echo bye >&2")
	if err != nil {
		t.Fatalf("exec: %v stderr=%q", err, stderr)
	} else if code != 0 || stdout != "hello\n" || stderr != "bye\n" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	stdout2, _, code2, err := sb.Exec("/bin/sh", "-c", "echo second")
	if err != nil {
		t.Fatalf("exec 2: %v", err)
	} else if code2 != 0 || stdout2 != "second\n" {
		t.Fatalf("code=%d stdout=%q", code2, stdout2)
	}
	_, _, code3, _ := sb.Exec("/bin/sh", "-c", "exit 7")
	if code3 != 7 {
		t.Fatalf("expected exit 7, got %d", code3)
	}
}
