package container

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/niklasfasching/x/snap"
	"github.com/niklasfasching/x/soup"
)

func TestMain(m *testing.M) {
	Dispatch(Funcs{SandboxTag: SandboxFunc}.Dispatch)
	os.Exit(m.Run())
}

func TestBuild(t *testing.T) {
	layersDir, ctxDir := t.TempDir(), t.TempDir()
	if err := errors.Join(
		os.WriteFile(filepath.Join(ctxDir, "deleted"), []byte("x"), 0644),
		os.WriteFile(filepath.Join(ctxDir, "changed"), []byte("old"), 0644),
	); err != nil {
		t.Fatal(err)
	}
	f, err := Parse(`
	  FROM alpine:latest
	  WORKDIR /app
	  COPY deleted changed .
	  RUN rm deleted && echo new > changed
	  RUN test ! -e deleted && grep -qx new changed
    `, ctxDir)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.Abs("testdata/http")
	c := soup.Transport{Cache: &soup.FileCache{Root: dir}}.Client()
	b := Builder{Registry: NewDockerRegistry(c), LayersDir: layersDir, UseSubIDMap: true}
	if _, err := b.Build(t.Context(), f, ctxDir, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestParse(t *testing.T) {
	f, err := Parse(`
      FROM ubuntu:24.04
      RUN apt-get install -y cowsay
      COPY . .
      LABEL mail
      CMD cowsay
    `, "/ctx")
	if err != nil {
		t.Fatal(err)
	}
	snap.Snap(t, f)
	if g, err := ParseString("FROM ubuntu:24.04", t.TempDir()); err != nil {
		t.Fatal(err)
	} else if g.BaseID == f.BaseID {
		t.Fatalf("base ids match across ctx dirs: %q", f.BaseID)
	}
}

func TestRecipeResolveArgs(t *testing.T) {
	r, err := ParseRecipeString(`
      FROM alpine:latest
      VOLUME ${FILES}/cmd/:/cmd:rw
      RUN ls /cmd
    `)
	if err != nil {
		t.Fatal(err)
	}
	f, err := r.Resolve(".", "", map[string]string{"FILES": "/tmp/files"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Layers[0].Mounts[0]; got != "/tmp/files/cmd/:/cmd:rw" {
		t.Fatalf("got %q", got)
	}
	if _, err := r.Resolve(".", "", nil); err == nil {
		t.Fatal("expected missing args error")
	}
}

func TestParseRecipeString(t *testing.T) {
	r, err := ParseRecipeString(`
      FROM alpine:latest
      RUN apk add go
      COPY . /src
      RUN go build -o /main /src
      CMD /main
    `)
	if err != nil {
		t.Fatal(err)
	}
	snap.Snap(t, r)
}

func TestRecipeResolve(t *testing.T) {
	r, err := ParseRecipeString(`
      FROM alpine:latest
      RUN apk add go
      COPY . /src
      RUN go build -o /main /src
    `)
	if err != nil {
		t.Fatal(err)
	}
	ctxA, ctxB := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(ctxA, "main.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(filepath.Join(ctxB, "main.go"), []byte("package main\nfunc main() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	a, err := r.Resolve(ctxA, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Resolve(ctxB, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.Layers[0].ID != b.Layers[0].ID {
		t.Fatalf("pre-copy run ids differ: %q != %q", a.Layers[0].ID, b.Layers[0].ID)
	}
	if a.Layers[1].ID == b.Layers[1].ID {
		t.Fatalf("copy ids match: %q", a.Layers[1].ID)
	}
	if a.Layers[2].ID == b.Layers[2].ID {
		t.Fatalf("post-copy run ids match: %q", a.Layers[2].ID)
	}
}

func TestRecipeResolveStage(t *testing.T) {
	r, err := ParseRecipeString(`
      FROM alpine:latest AS base
      RUN apk add --no-cache go chromium-headless-shell
      ENV HEADLESS_EXECUTABLE=/usr/bin/chromium-headless-shell

      VOLUME ${cacheDir}:/cache:rw
      VOLUME ${modDir}:/x:ro
      ENV HOME=/root
      ENV GOMODCACHE=/cache/mod
      ENV GOCACHE=/cache/build

      FROM base AS app
      VOLUME ${pkgDir}/cmd:/work/cmd:rw
      WORKDIR /work/cmd
      RUN rm -f go.mod go.sum && go build -modfile=/x/go.mod -mod=readonly -o /main .
      CMD /main
    `)
	if err != nil {
		t.Fatal(err)
	}
	f, err := r.Resolve(".", "app", map[string]string{"cacheDir": "/cache", "modDir": "/x", "pkgDir": "/pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Base != "alpine:latest" || len(f.Layers) != 2 || f.CMD.V != "/main" {
		t.Fatalf("unexpected file: %#v", f)
	}
	f, err = r.Resolve(".", "base", map[string]string{"cacheDir": "/cache", "modDir": "/x"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Base != "alpine:latest" || len(f.Layers) != 1 || f.CMD.V != "" {
		t.Fatalf("unexpected base file: %#v", f)
	}
}

func TestPruneFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"base", "keep", "drop"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	b := Builder{LayersDir: dir}
	f := &File{BaseID: "base", Layers: []CMD{{ID: "keep"}}}
	if err := b.PruneFiles(f); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "drop")); !os.IsNotExist(err) {
		t.Fatalf("drop layer err=%v", err)
	}
	for _, name := range []string{"base", "keep"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}
