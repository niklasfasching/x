package mkv

import (
	"io"
	"os"
	"testing"

	"github.com/niklasfasching/x/snap"
)

func testSubWriter(t *testing.T, cued bool) {
	ensureTestMKV(t, "testdata/test.mkv")
	f, err := os.Open("testdata/test.mkv")
	if err != nil {
		t.Fatal("failed to open", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal("failed to stat", err)
	}
	c := make(chan []*Sub, 100)
	drain := func() []*Sub {
		subs := []*Sub{}
		for {
			select {
			case s := <-c:
				subs = append(subs, s...)
			default:
				return subs
			}
		}
	}
	m := &MKV{}
	if cued {
		m, err = Parse(f, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
	}
	r := NewSubWriter(m, c)
	if _, err := io.CopyN(r, f, fi.Size()/2); err != nil {
		t.Fatal(err)
	}
	subs1 := drain()
	if _, err := io.CopyN(r, f, fi.Size()/3); err != nil {
		t.Fatal(err)
	}
	subs2 := drain()
	if _, err := io.Copy(r, f); err != nil {
		t.Fatal(err)
	}
	subs3 := drain()
	snap.Snap(t, map[string]any{
		"mkv": map[string]any{
			"info":   r.MKV.Segment.Info,
			"cues":   len(r.MKV.Segment.Cues.Points),
			"tracks": r.MKV.Tracks(),
		},
		"subs": []any{subs1, subs2, subs3},
	})
}

func TestSubWriter(t *testing.T) {
	t.Run("cued", func(t *testing.T) { testSubWriter(t, true) })
	t.Run("uncued", func(t *testing.T) { testSubWriter(t, false) })
}
