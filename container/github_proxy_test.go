package container

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niklasfasching/x/util"
)

func TestGitHubProxyClone(t *testing.T) {
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return nil, fmt.Errorf("unexpected fallthrough dial: %s", addr)
	}
	handlers := map[string]http.Handler{
		"github.localhost": NewGitHubProxyHandler("", nil),
	}
	inner := NewProxy(dial)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(w, r.WithContext(WithHostProxy(r.Context(), handlers)))
	}))
	defer srv.Close()

	dir := filepath.Join(t.TempDir(), "x")
	cmd := exec.CommandContext(t.Context(), "git",
		"-c", "http.proxy="+srv.URL,
		"clone", "--depth=1", "--quiet",
		"http://github.localhost/niklasfasching/x.git", dir)
	cmd.Stderr, cmd.Stdout = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git clone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("missing .git: %v", err)
	}
}

func TestGitHubProxyCloneInContainer(t *testing.T) {
	if testing.Short() {
		t.Skip("builds an alpine+git image and hits github.com")
	}
	layersDir := filepath.Join(os.TempDir(), "x-container-test-layers")
	if err := os.MkdirAll(layersDir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := ParseString(`
		FROM alpine:latest
		RUN apk add --no-cache git ca-certificates
		CMD /bin/sh
	`, ".")
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithHostProxy(context.Background(), map[string]http.Handler{
		"github.localhost": NewGitHubProxyHandler("", nil),
	})
	b := &Builder{
		Registry:  NewDockerRegistry(nil),
		LayersDir: layersDir,
		Proxy:     NewProxy(util.NewPublicDialer(nil)),
	}
	img, err := b.Build(ctx, f, ".", os.Stderr, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	w := &bytes.Buffer{}
	err = img.Run(ctx, Spec{Stdout: w, Stderr: w}, "/bin/sh", "-lc",
		`git clone --depth=1 --quiet http://github.localhost:8000/niklasfasching/x.git /tmp/x && ls /tmp/x/.git`)
	if err != nil {
		t.Fatalf("%v\n%s", err, w.String())
	}
	if !strings.Contains(w.String(), "HEAD") {
		t.Fatalf("missing .git contents:\n%s", w.String())
	}
}
