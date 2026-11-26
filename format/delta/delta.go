package delta

import (
	"fmt"
	"html"
	"strings"
)

type Delta []Hunk
type Hunk struct {
	Skip int
	Del  []string
	Add  []string
}

// adapted from https://archive.is/RzNUm#selection-192.0-192.1
// PATTERN MATCHING: THE GESTALT APPROACH
// John W. Ratcliff, David E. Metzener
type Ops []Op
type Op struct {
	Type string
	Vs   []string
}

func Diff(v1, v2, sep string) Ops {
	return diff(strings.Split(v1, sep), strings.Split(v2, sep))
}

func NewReverseDelta(current string, parent string) (Delta, error) {
	ops, delta, skip := Diff(current, parent, "\n"), Delta{}, 0
	h, hasH := Hunk{}, false
	flush := func() {
		if hasH {
			delta = append(delta, h)
			h, hasH = Hunk{}, false
		}
	}
	for _, op := range ops {
		switch op.Type {
		case "=":
			flush()
			skip += len(op.Vs)
		case "-":
			if !hasH {
				h, hasH = Hunk{Skip: skip}, true
				skip = 0
			}
			h.Del = append(h.Del, op.Vs...)
		case "+":
			if !hasH {
				h, hasH = Hunk{Skip: skip}, true
				skip = 0
			}
			h.Add = append(h.Add, op.Vs...)
		default:
			return nil, fmt.Errorf("invalid diff op %q", op.Type)
		}
	}
	flush()
	return delta, nil
}

func ApplyReverseDelta(current string, delta Delta) (string, error) {
	src, dst, i := strings.Split(current, "\n"), []string{}, 0
	for hi, h := range delta {
		if h.Skip < 0 {
			return "", fmt.Errorf("invalid hunk %d: negative skip %d", hi, h.Skip)
		}
		if end := i + h.Skip; end > len(src) {
			return "", fmt.Errorf("invalid hunk %d: skip out of range", hi)
		} else {
			dst, i = append(dst, src[i:end]...), end
		}
		if end := i + len(h.Del); end > len(src) {
			return "", fmt.Errorf("invalid hunk %d: delete out of range", hi)
		} else {
			for j, v := range h.Del {
				if src[i+j] != v {
					return "", fmt.Errorf("invalid hunk %d: delete mismatch at line %d", hi, i+j)
				}
			}
			i = end
		}
		dst = append(dst, h.Add...)
	}
	return strings.Join(append(dst, src[i:]...), "\n"), nil
}

func diff(v1s, v2s []string) []Op {
	v1m := map[string][]int{}
	for i, v := range v1s {
		v1m[v] = append(v1m[v], i)
	}
	// We're looking for the longest match between v1s and v2s
	// m1 and m2 keep are the starting positions of the longest match in v1s and v2s respectively
	// we build a new (n)mls map for each value in v2s since we're only ever interested in the mls
	// that matched the previous v2 value as well
	mls, ml, m1, m2 := map[int]int{}, 0, 0, 0
	for i2, v := range v2s {
		nmls := map[int]int{}
		for _, i1 := range v1m[v] {
			if nmls[i1] = mls[i1-1] + 1; nmls[i1] > ml {
				ml = nmls[i1]
				m1, m2 = i1-ml+1, i2-ml+1
			}
		}
		mls = nmls
	}
	if ml > 0 {
		return append(append(
			diff(v1s[:m1], v2s[:m2]),
			Op{"=", v2s[m2 : m2+ml]}),
			diff(v1s[m1+ml:], v2s[m2+ml:])...,
		)
	}
	ops := []Op{}
	if len(v1s) != 0 {
		ops = append(ops, Op{"-", v1s})
	}
	if len(v2s) != 0 {
		ops = append(ops, Op{"+", v2s})
	}
	return ops
}

func (ops Ops) Render(color bool, filter func(Op) bool) (string, bool) {
	w, cs, d := &strings.Builder{}, map[string]int{"=": 37, "-": 31, "+": 32}, false
	for _, op := range ops {
		d = d || op.Type != "="
		if filter != nil && !filter(op) {
			continue
		}
		for _, v := range op.Vs {
			if s := fmt.Sprintf("%s %s", op.Type, v); !color {
				fmt.Fprintf(w, "%s\n", s)
			} else {
				fmt.Fprintf(w, "\033[0;%dm%s\033[0m\n", cs[op.Type], s)
			}
		}
	}
	return w.String(), !d
}

func (ops Ops) HTML(filter func(Op) bool) string {
	w := &strings.Builder{}
	fmt.Fprint(w, `<pre style="margin:0">`)
	for _, op := range ops {
		if filter != nil && !filter(op) {
			continue
		}
		c := ""
		switch op.Type {
		case "+":
			c = "#1f7a3d"
		case "-":
			c = "#bb2b2b"
		}
		for _, v := range op.Vs {
			line := html.EscapeString(fmt.Sprintf("%s %s", op.Type, v))
			if c == "" {
				fmt.Fprintf(w, `<span style="display:block">%s</span>`, line)
			} else {
				fmt.Fprintf(w, `<span style="display:block;color:%s">%s</span>`, c, line)
			}
		}
	}
	fmt.Fprint(w, `</pre>`)
	return w.String()
}
