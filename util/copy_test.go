package util

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"
)

type file struct {
	mode          os.FileMode
	path, content string
}

func TestCopyReceive(t *testing.T) {
	syncDirs(t, "main source", []file{
		{0644, ".gitignore", "main"},
		{0755, "main", "binary"},
		{0644, "cmd/app/main.go", "package main"},
	}, nil, map[string]bool{"main": true})

	syncDirs(t, "create", []file{
		{0644, "foo", "bar"},
	}, nil, nil)

	syncDirs(t, "modify,delete", []file{
		{0644, "foo", "bar"},
	}, []file{
		{0777, "foo", ""},
		{0644, "baz", "bam"},
	}, nil)

	syncDirs(t, "gitignore", []file{
		{0644, "foo", "src"},
		{0644, "baz", "src"},
		{0644, ".gitignore", "baz"},
	}, []file{
		{0777, "foo", "dst"},
		{0644, "baz", "dst"},
	}, map[string]bool{
		"baz": true,
	})

	syncDirs(t, "gitignore dir", []file{
		{0644, "foo/bar", "src"},
		{0644, "foo/baz", "src"},
		{0644, "foo/foo", "src"},
		{0644, ".gitignore", "/foo/"},
	}, []file{}, map[string]bool{
		"foo/bar": true,
		"foo/baz": true,
		"foo/foo": true,
	})
}

func syncDirs(t *testing.T, name string, srcFs, dstFs []file, ignored map[string]bool) {
	t.Run(name, func(t *testing.T) {
		dir := t.TempDir()
		srcDir, dstDir := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
		for _, f := range srcFs {
			path := filepath.Join(srcDir, f.path)
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			} else if err := os.WriteFile(path, []byte(f.content), f.mode); err != nil {
				t.Fatal(f.path, err)
			}
		}
		sr, sw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer sr.Close()
		defer sw.Close()
		rr, rw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer rr.Close()
		defer rw.Close()
		r := NewPipe(sr, rw)
		s := NewPipe(rr, sw)
		g, cancel := errgroup.Group{}, func() {
			time.Sleep(100 * time.Millisecond)
			_, _, _, _ = sw.Close(), sr.Close(), rw.Close(), rr.Close()
		}
		g.Go(func() error {
			defer cancel()
			if _, err := s.Send(srcDir, dstDir); err != nil {
				return fmt.Errorf("send: %w", err)
			}
			return nil
		})
		g.Go(func() error {
			defer cancel()
			if err := r.Receive(); err != nil {
				return fmt.Errorf("receive: %w", err)
			}
			return nil
		})
		if err := g.Wait(); err != nil {
			t.Fatal(err)
		}
		fs := []file{}
		err = filepath.Walk(dstDir, func(path string, fi os.FileInfo, err error) error {
			if fi.IsDir() {
				return nil
			}
			rpath, err := filepath.Rel(dstDir, path)
			if err != nil {
				return err
			}
			bs, err := os.ReadFile(path)
			fs = append(fs, file{fi.Mode(), rpath, string(bs)})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		expFs := []file{}
		for _, f := range srcFs {
			if !ignored[f.path] {
				expFs = append(expFs, f)
			}
		}
		if len(fs) != len(expFs) {
			t.Fatalf("file count mismatch: %v != %v", len(fs), len(expFs))
		}
		sort.Slice(fs, func(i, j int) bool { return fs[i].path < fs[j].path })
		sort.Slice(expFs, func(i, j int) bool { return expFs[i].path < expFs[j].path })
		for i := range fs {
			if fs[i] != expFs[i] {
				t.Fatalf("file mismatch: %v != %v", fs[i], expFs[i])
			}
		}
	})
}
