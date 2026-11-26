package ai

import (
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type WriteFS interface {
	fs.FS
	Write(path string, data []byte) error
	Move(old, new string) error
	Delete(path string) error
}

type FS map[string]fs.FS

func (m FS) resolve(p string) (fs.FS, string, error) {
	p = relPath(p)
	if p == "" {
		return nil, "", nil
	}
	root, rel, ok := strings.Cut(p, "/")
	if !ok {
		rel = "."
	}
	if fsys, ok := m[root]; ok {
		return fsys, rel, nil
	}
	return nil, "", fs.ErrNotExist
}

func (m FS) Open(name string) (fs.File, error) {
	fsys, rel, err := m.resolve(name)
	if err != nil {
		return nil, err
	} else if fsys == nil {
		keys := slices.Collect(maps.Keys(m))
		slices.Sort(keys)
		return &staticDir{name: ".", entries: keys}, nil
	}
	f, err := fsys.Open(rel)
	return f, m.wrap(name, err)
}

func (m FS) Write(p string, data []byte) error {
	fsys, rel, err := m.resolve(p)
	if err != nil {
		return err
	}
	if w, ok := fsys.(WriteFS); ok {
		return m.wrap(p, w.Write(rel, data))
	}
	return fmt.Errorf("read-only path: %q", p)
}

func (m FS) Move(old, new string) error {
	fsys, oldRel, err := m.resolve(old)
	if err != nil {
		return err
	}
	newFsys, newRel, err := m.resolve(new)
	if err != nil {
		return err
	}
	if fsys != newFsys {
		return fmt.Errorf("cross-mount move not supported: %q -> %q", old, new)
	}
	if w, ok := fsys.(WriteFS); ok {
		return m.wrap(old, w.Move(oldRel, newRel))
	}
	return fmt.Errorf("read-only path: %q", old)
}

func (m FS) Delete(p string) error {
	fsys, rel, err := m.resolve(p)
	if err != nil {
		return err
	}
	if w, ok := fsys.(WriteFS); ok {
		return m.wrap(p, w.Delete(rel))
	}
	return fmt.Errorf("read-only path: %q", p)
}

func (m FS) wrap(p string, err error) error {
	if err != nil && !strings.Contains(err.Error(), p) {
		return fmt.Errorf("%s: %w", p, err)
	}
	return err
}

type staticDir struct {
	name    string
	entries []string
	offset  int
}

func (s *staticDir) Name() string               { return s.name }
func (s *staticDir) Size() int64                { return 0 }
func (s *staticDir) Mode() fs.FileMode          { return fs.ModeDir | 0o555 }
func (s *staticDir) ModTime() time.Time         { return time.Now() }
func (s *staticDir) IsDir() bool                { return true }
func (s *staticDir) Sys() any                   { return nil }
func (s *staticDir) Stat() (fs.FileInfo, error) { return s, nil }
func (s *staticDir) Close() error               { return nil }
func (s *staticDir) Read([]byte) (int, error)   { return 0, io.EOF }
func (s *staticDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		n = len(s.entries) - s.offset
	}
	if s.offset >= len(s.entries) {
		return nil, io.EOF
	}
	res := make([]fs.DirEntry, 0, n)
	for i := 0; i < n && s.offset < len(s.entries); i++ {
		res = append(res, fs.FileInfoToDirEntry(&staticDir{name: s.entries[s.offset]}))
		s.offset++
	}
	return res, nil
}

type RWDir string

func (d RWDir) Open(name string) (fs.File, error) { return os.DirFS(string(d)).Open(name) }
func (d RWDir) Write(name string, data []byte) error {
	p, err := d.path(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0644)
}
func (d RWDir) Delete(name string) error {
	p, err := d.path(name)
	if err != nil {
		return err
	}
	return os.RemoveAll(p)
}
func (d RWDir) Move(old, new string) error {
	oldP, err := d.path(old)
	if err != nil {
		return err
	}
	newP, err := d.path(new)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(newP), 0755); err != nil {
		return err
	}
	return os.Rename(oldP, newP)
}
func (d RWDir) path(name string) (string, error) {
	rel := relPath(name)
	if rel == "" || rel == "." {
		return "", fmt.Errorf("invalid path: %q", name)
	}
	return filepath.Join(string(d), filepath.FromSlash(rel)), nil
}

func relPath(p string) string {
	return strings.TrimPrefix(path.Clean("/"+p), "/")
}
