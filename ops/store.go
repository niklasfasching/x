package ops

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

type Store struct {
	Dir       string
	Keep, Gap time.Duration
	f         *os.File
	names     []string
	day       string
}

const layout = "20060102T150405.000"

var le = binary.LittleEndian

func segmentStart(f string) time.Time {
	t, _ := time.Parse(layout, filepath.Base(f))
	return t
}

func (l *Store) files() []string {
	fs, _ := filepath.Glob(filepath.Join(l.Dir, "2*"))
	return fs
}

func (l *Store) Write(t time.Time, v map[string]float64) error {
	day, names := t.Format(time.DateOnly), slices.Collect(maps.Keys(v))
	if day == l.day {
		names = append(names, l.names...)
	}
	if names = slices.Compact(slices.Sorted(slices.Values(names))); l.f == nil || !slices.Equal(names, l.names) {
		if err := l.rotate(t, day, names); err != nil {
			return err
		}
	}
	row := le.AppendUint64(nil, uint64(t.UnixMilli()))
	for _, name := range l.names {
		x, ok := v[name]
		if !ok {
			x = math.NaN()
		}
		row = le.AppendUint32(row, math.Float32bits(float32(x)))
	}
	_, err := l.f.Write(row)
	return err
}

func (l *Store) rotate(t time.Time, day string, names []string) error {
	header, err := json.Marshal(names)
	if err != nil {
		return err
	} else if l.f != nil {
		if err := l.f.Close(); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(l.Dir, 0755); err != nil {
		return err
	} else if l.f, err = os.Create(filepath.Join(l.Dir, t.UTC().Format(layout))); err != nil {
		return err
	} else if _, err := l.f.Write(append(header, '\n')); err != nil {
		return err
	}
	l.names, l.day = names, day
	for _, f := range l.files() {
		if t.Sub(segmentStart(f)) > l.Keep+24*time.Hour {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *Store) Read(t0, t1 time.Time, n int, keep, sum func(string) bool) (map[string][][]float64, error) {
	type acc struct {
		bucket      int64
		last, total float64
		lo, hi      [2]float64
		open, sum   bool
		out         [][]float64
	}
	a0, a1, accs, fs := float64(t0.UnixMilli()), float64(t1.UnixMilli()), map[string]*acc{}, l.files()
	f32 := func(v float64) float64 {
		v, _ = strconv.ParseFloat(strconv.FormatFloat(v, 'g', -1, 32), 64)
		return v
	}
	flush := func(a *acc) {
		if !a.open {
			return
		}
		x, y := a.lo, a.hi
		if x[0] > y[0] {
			x, y = y, x
		}
		if a.out, a.open = append(a.out, []float64{x[0], f32(x[1])}), false; y[0] != x[0] {
			a.out = append(a.out, []float64{y[0], f32(y[1])})
		}
	}
	for i, f := range fs {
		if i+1 < len(fs) && segmentStart(fs[i+1]).Before(t0) {
			continue
		} else if segmentStart(f).After(t1) {
			break
		}
		bs, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		header, rows, _ := bytes.Cut(bs, []byte("\n"))
		names, cols := []string{}, map[int]*acc{}
		if err := json.Unmarshal(header, &names); err != nil {
			slog.Warn("skip segment", "file", f, "err", err)
			continue
		}
		for j, name := range names {
			if keep(name) {
				if accs[name] == nil {
					accs[name] = &acc{sum: sum(name)}
				}
				cols[j] = accs[name]
			}
		}
		for w := 8 + 4*len(names); len(rows) >= w; rows = rows[w:] {
			if t := float64(le.Uint64(rows)); t >= a0 && t <= a1 {
				for j, a := range cols {
					v := float64(math.Float32frombits(le.Uint32(rows[8+4*j:])))
					if a.last != 0 && t-a.last > float64(l.Gap.Milliseconds()) || math.IsNaN(v) {
						flush(a)
						if len(a.out) > 0 && len(a.out[len(a.out)-1]) == 2 {
							a.out = append(a.out, []float64{a.last + 1})
						}
					}
					if math.IsNaN(v) {
						a.last = t
						continue
					} else if a.sum && a.last != 0 && t-a.last <= float64(l.Gap.Milliseconds()) {
						a.total += v * (t - a.last) / 1000
					}
					if a.last = t; a.sum {
						v = a.total
					}
					if b, p := int64((t-a0)*float64(n)/(a1-a0+1)), [2]float64{t, v}; !a.open || b != a.bucket {
						flush(a)
						a.bucket, a.lo, a.hi, a.open = b, p, p, true
					} else if v < a.lo[1] {
						a.lo = p
					} else if v > a.hi[1] {
						a.hi = p
					}
				}
			}
		}
	}
	out := map[string][][]float64{}
	for name, a := range accs {
		if flush(a); len(a.out) > 0 {
			out[name] = a.out
		}
	}
	return out, nil
}

func (l *Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, errF := strconv.ParseInt(q.Get("from"), 10, 64)
	to, errT := strconv.ParseInt(q.Get("to"), 10, 64)
	n, errN := strconv.Atoi(q.Get("n"))
	if errF != nil || errT != nil || errN != nil || to <= from || n < 1 {
		http.Error(w, "need from, to (unix ms), n", 400)
		return
	}
	match := func(globs []string, all bool) func(string) bool {
		return func(name string) bool {
			return all && len(globs) == 0 || slices.ContainsFunc(globs, func(m string) bool {
				ok, _ := path.Match(m, name)
				return ok
			})
		}
	}
	series, err := l.Read(time.UnixMilli(from), time.UnixMilli(to), min(n, 4000), match(q["match"], true), match(q["sum"], false))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(series); err != nil {
		slog.Error("ops: encode metrics", "err", err)
	}
}
