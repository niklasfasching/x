package container

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
)

type Runtime struct {
	Builder
	Recipe Recipe
	Args   []string
	Stage  string
	File   *File
	Limits map[int]uint64
	sync.Mutex
}

func (r *Runtime) Build(ctx context.Context, ctxDir string, stdout, stderr io.Writer, args ...string) ([]string, error) {
	m := map[string]string{}
	for args := append(slices.Clone(r.Args), args...); len(args) > 0; args = args[2:] {
		m[args[0]] = args[1]
	}
	next, err := r.Recipe.Resolve(ctxDir, r.Stage, m)
	if err != nil {
		return nil, err
	} else if _, err := r.Builder.Build(ctx, next, ctxDir, stdout, stderr); err != nil {
		return nil, err
	}
	r.Lock()
	r.File = next
	r.Unlock()
	return slices.Sorted(maps.Keys(next.LayerIDs())), nil
}

func (r *Runtime) Run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args ...string) error {
	r.Lock()
	argv := append(r.File.CMD.Argv(), args...)
	r.Unlock()
	return r.run(ctx, stdin, stdout, stderr, argv...)
}

func (r *Runtime) Exec(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, argv ...string) error {
	return r.run(ctx, stdin, stdout, stderr, argv...)
}

func (r *Runtime) run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, argv ...string) error {
	if len(argv) == 0 {
		return fmt.Errorf("run: empty argv")
	}
	r.Lock()
	f, limits := r.File, r.Limits
	r.Unlock()
	spec := Spec{Stdin: stdin, Stdout: stdout, Stderr: stderr, Proxy: r.Builder.Proxy}
	return Run(ctx, f.Job(r.Builder.LayersDir, "", "", limits, argv...), spec)
}
