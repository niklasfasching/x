package git

import (
	"strings"
	"testing"
)

type path struct {
	path    string
	ignored bool
}

func TestIgnore(t *testing.T) {
	testIgnore(t, "whole path component", []string{
		"main",
	}, []path{
		{"main", true},
		{"cmd/app/main", true},
		{"main/file.go", true},
		{"main.go", false},
		{"cmd/app/main.go", false},
		{"domain", false},
		{"domain/file.go", false},
	})

	testIgnore(t, "rooted dir", []string{
		"/rooted/",
	}, []path{
		{"foo", false},
		{"bar/baz", false},
		{"rooted", false},
		{"rooted/", true},
		{"rooted/foo", true},
	})

	testIgnore(t, "simple single star", []string{
		"/*.foo",
		"*.bar",
	}, []path{
		{"a.foo", true},
		{"foo/b.foo", false},
		{"a.bar", true},
		{"foo/b.bar", true},
		{"foo/baz/b.bar", true},
	})

	testIgnore(t, "complex single star", []string{
		"*/baz",
		"/foo/*/foo",
	}, []path{
		{"baz", true}, // ?
		{"foo/baz", true},
		{"bar/baz", true},
		{"foo/bar/bam", false},
		{"foo/bar/foo", true},
		{"foo/baz/foo", true},
		{"foo/bar/bam/foo", false},
	})

	testIgnore(t, "star matches empty", []string{
		"foo.bar*",
	}, []path{
		{"foo.bar", true},
		{"foo.bar.baz", true},
		{"x/foo.bar", true},
		{"foo.ba", false},
	})
	testIgnore(t, "dot", []string{
		"*.mkv",
	}, []path{
		{"foo.mkv", true}, // ?
		{"foo/bar.mkv", true},
		{".mkv", true},
		{"xyzmkv", false},
	})
}

func testIgnore(t *testing.T, name string, ignorePatterns []string, paths []path) {
	t.Run(name, func(t *testing.T) {
		g, err := NewIgnore("/test/", strings.Join(ignorePatterns, "\n"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range paths {
			if p.ignored != g.IsIgnored("/test/"+strings.TrimPrefix(p.path, "/")) {
				t.Fatalf("expected %q ignore to be %v", p.path, p.ignored)
			}
		}
	})
}
