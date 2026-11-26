package ops

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestStore(t *testing.T) {
	l, t0 := &Store{Dir: t.TempDir(), Keep: time.Hour, Gap: 90 * time.Second}, time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for i, v := range []float64{1, 5, 2, 3, math.NaN(), 4, 6} {
		m := map[string]float64{"a": v}
		if i >= 2 {
			m["b"] = 10
		}
		if err := l.Write(t0.Add(time.Duration(i)*30*time.Second), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Write(t0.Add(10*time.Minute), map[string]float64{"a": 7}); err != nil {
		t.Fatal(err)
	}
	if fs := l.files(); len(fs) != 2 {
		t.Fatalf("files %v", fs)
	}
	ms := func(s int) float64 { return float64(t0.Add(time.Duration(s) * time.Second).UnixMilli()) }
	for _, tc := range []struct {
		n    int
		want map[string][][]float64
	}{
		{1000, map[string][][]float64{
			"a": {{ms(0), 1}, {ms(30), 5}, {ms(60), 2}, {ms(90), 3}, {ms(90) + 1}, {ms(150), 4}, {ms(180), 6}, {ms(180) + 1}, {ms(600), 7}},
			"b": {{ms(60), 10}, {ms(90), 10}, {ms(120), 10}, {ms(150), 10}, {ms(180), 10}, {ms(180) + 1}},
		}},
		{1, map[string][][]float64{
			"a": {{ms(0), 1}, {ms(30), 5}, {ms(90) + 1}, {ms(150), 4}, {ms(180), 6}, {ms(180) + 1}, {ms(600), 7}},
			"b": {{ms(60), 10}, {ms(180) + 1}},
		}},
	} {
		got, err := l.Read(t0, t0.Add(11*time.Minute), tc.n, func(string) bool { return true }, func(name string) bool { return name == "s" })
		if err != nil {
			t.Fatal(err)
		}
		bs, errG := json.Marshal(got)
		want, errW := json.Marshal(tc.want)
		if errG != nil || errW != nil {
			t.Fatal(errG, errW)
		} else if string(bs) != string(want) {
			t.Fatalf("n=%d got\n%s\nwant\n%s", tc.n, bs, want)
		}
	}
}

func TestStoreSum(t *testing.T) {
	l, t0 := &Store{Dir: t.TempDir(), Keep: time.Hour, Gap: 90 * time.Second}, time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for i := range 3 {
		if err := l.Write(t0.Add(time.Duration(i)*30*time.Second), map[string]float64{"s": 2, "r": 2}); err != nil {
			t.Fatal(err)
		}
	}
	all, sum := func(string) bool { return true }, func(name string) bool { return name == "s" }
	got, err := l.Read(t0, t0.Add(time.Minute), 1000, all, sum)
	if err != nil {
		t.Fatal(err)
	} else if s, r := got["s"], got["r"]; len(s) != 3 || s[0][1] != 0 || s[1][1] != 60 || s[2][1] != 120 || r[2][1] != 2 {
		t.Fatalf("%v", got)
	}
}

func TestStoreEmpty(t *testing.T) {
	l, t0 := &Store{Dir: t.TempDir(), Keep: time.Hour, Gap: 90 * time.Second}, time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if err := l.Write(t0, map[string]float64{"gone": 1, "a": 1}); err != nil {
		t.Fatal(err)
	} else if err := l.Write(t0.Add(time.Hour), map[string]float64{"a": 2}); err != nil {
		t.Fatal(err)
	}
	all, none := func(string) bool { return true }, func(string) bool { return false }
	if got, err := l.Read(t0.Add(30*time.Minute), t0.Add(2*time.Hour), 10, all, none); err != nil {
		t.Fatal(err)
	} else if _, ok := got["gone"]; ok || len(got["a"]) != 1 {
		t.Fatalf("%v", got)
	}
}
