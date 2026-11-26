package util

import (
	"bytes"
	"context"
	"encoding/gob"
	"os"
	"testing"
	"time"
)

func TestFileCacheDelete(t *testing.T) {
	d := t.TempDir()
	c, err := NewFileCache[string](d, "cache", ".gob", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get("k1", func() (string, error) { return "v1", nil }); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete("k1"); err != nil {
		t.Fatal(err)
	}
	n := 0
	v, err := c.Get("k1", func() (string, error) {
		n++
		return "v2", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if v != "v2" {
		t.Fatalf("expected=%q actual=%q", "v2", v)
	}
	if n != 1 {
		t.Fatalf("expected=%d actual=%d", 1, n)
	}
}

func TestFileCacheMap(t *testing.T) {
	d := t.TempDir()
	c, err := NewFileCache[string](d, "cache", ".gob", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get("k1", func() (string, error) { return "v1", nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get("k2", func() (string, error) { return "v2", nil }); err != nil {
		t.Fatal(err)
	}
	m := c.Map()
	if len(m) != 2 {
		t.Fatalf("expected=%d actual=%d", 2, len(m))
	}
	if m["k1"] != "v1" {
		t.Fatalf("expected=%q actual=%q", "v1", m["k1"])
	}
	if m["k2"] != "v2" {
		t.Fatalf("expected=%q actual=%q", "v2", m["k2"])
	}
}

func TestFileCacheMapSkipsExpiredAndLegacyEntries(t *testing.T) {
	d := t.TempDir()
	c, err := NewFileCache[string](d, "cache", ".gob", time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get("k1", func() (string, error) { return "v1", nil }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if len(c.Map()) != 0 {
		t.Fatalf("expected=%d actual=%d", 0, len(c.Map()))
	}
	c, err = NewFileCache[string](d, "cache2", ".gob", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode("legacy"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d+"/cache2/legacy.gob", b.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if len(c.Map()) != 0 {
		t.Fatalf("expected=%d actual=%d", 0, len(c.Map()))
	}
}

func TestRingCacheEvictsLeastRecentlyUsed(t *testing.T) {
	misses := 0
	c := NewRingCache(2, func(_ context.Context, k string) (string, error) {
		misses++
		return "v" + k, nil
	})
	ctx := context.Background()
	for _, k := range []string{"a", "b", "a", "c", "a", "d"} {
		if v, err := c.Get(ctx, k); err != nil || v != "v"+k {
			t.Fatalf("get %q: %q, %v", k, v, err)
		}
	}
	// a stays hot throughout, b and c age out
	if misses != 4 {
		t.Fatalf("%d misses, want 4", misses)
	} else if _, err := c.Get(ctx, "a"); err != nil || misses != 4 {
		t.Errorf("a was evicted despite being the most recently used")
	} else if _, err := c.Get(ctx, "b"); err != nil || misses != 5 {
		t.Errorf("b should have aged out")
	}
}
