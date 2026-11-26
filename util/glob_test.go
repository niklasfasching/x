package util

import (
	"sort"
	"testing"
	"testing/fstest"

	"golang.org/x/exp/slices"
)

func TestGlob(t *testing.T) {
	vfs := fstest.MapFS{
		"foo/bar/baz.go":     {},
		"foo/bar/noo.go":     {},
		"foo/baz.go":         {},
		"hoo/bar.go":         {},
		"zzz.go":             {},
		"foo/bar/ignore.txt": {},
	}
	tc := map[string][]string{
		`*.go`:        []string{`zzz.go`},
		`**/*.go`:     []string{`foo/bar/baz.go`, `foo/bar/noo.go`, `foo/baz.go`, `hoo/bar.go`, `zzz.go`},
		`foo/*.go`:    []string{`foo/baz.go`},
		`foo/**/*.go`: []string{`foo/bar/baz.go`, `foo/bar/noo.go`, `foo/baz.go`},
		`*/*.go`:      []string{`foo/baz.go`, `hoo/bar.go`},
		`*oo/**/*.go`: []string{`foo/bar/baz.go`, `foo/bar/noo.go`, `foo/baz.go`, `hoo/bar.go`},
	}
	for pattern, expected := range tc {
		got, err := Glob(vfs, ".", pattern)
		if err != nil {
			t.Fatalf("glob: %v", err)
		}
		sort.Strings(got)
		sort.Strings(expected)
		if !slices.Equal(got, expected) {
			t.Errorf("ptn %q: exp %v, got %v", pattern, expected, got)
		}
	}
}
