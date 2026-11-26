package delta_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/niklasfasching/x/format/delta"
	"github.com/niklasfasching/x/format/jml"
	"github.com/niklasfasching/x/snap"
)

func TestDiff(t *testing.T) {
	s, join := snap.New(t), func(xs ...int) (s string) {
		for _, x := range xs {
			s += strconv.Itoa(x) + "\n"
		}
		return strings.TrimSpace(s)
	}
	run := func(k, a, b string) {
		t.Run(k, func(t *testing.T) {
			d, eq := delta.Diff(a, b, "\n").Render(false, nil)
			s.Snap(t, &jml.JML{V: map[string]any{"a": a, "b": b, "diff": d, "eq": eq}})
		})
	}
	run("insert", join(1, 2, 3, 3), join(1, 2, 3, 6, 3))
	run("delete", join(1, 2, 3, 3), join(1, 3, 3))
	run("replace", join(1, 2, 3, 3), join(4, 5, 6))
	run("complex", join(1, 2, 3, 3), join(4, 1, 2, 5, 3, 6, 3))
}

func TestReverseDelta(t *testing.T) {
	s, join := snap.New(t), func(xs ...int) (s string) {
		for _, x := range xs {
			s += strconv.Itoa(x) + "\n"
		}
		return strings.TrimSpace(s)
	}
	cases := []struct{ name, from, to string }{
		{"equal", join(1, 2, 3), join(1, 2, 3)},
		{"insert", join(1, 2, 3, 3), join(1, 2, 3, 6, 3)},
		{"delete", join(1, 2, 3, 3), join(1, 3, 3)},
		{"replace", join(1, 2, 3, 3), join(4, 5, 6)},
		{"complex", join(1, 2, 3, 3), join(4, 1, 2, 5, 3, 6, 3)},
		{"empty_to_text", "", "a\nb"},
		{"text_to_empty", "a\nb", ""},
		{"trailing_newline", "a\n", "a\nb\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := delta.NewReverseDelta(tc.from, tc.to)
			if err != nil {
				t.Fatal(err)
			} else if got, err := delta.ApplyReverseDelta(tc.from, d); err != nil {
				t.Fatal(err)
			} else if got != tc.to {
				t.Fatalf("got %q, want %q", got, tc.to)
			}
			s.KeyedSnap(t, tc.name, map[string]any{"from": tc.from, "to": tc.to, "delta": d})
		})
	}
}

func TestApplyReverseDeltaMismatch(t *testing.T) {
	if d, err := delta.NewReverseDelta("a\nb\nc", "a\nx\nc"); err != nil {
		t.Fatal(err)
	} else if _, err := delta.ApplyReverseDelta("a\nz\nc", d); err == nil {
		t.Fatal("expected strict mismatch error")
	}
}
