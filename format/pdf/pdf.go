package pdf

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"crypto/md5"
	"crypto/rc4"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

type (
	Section = struct {
		Title, Text string
		Page        int
	}
	Run = struct {
		Text       string
		X, Y, W, H float64
	}
	dict   = map[string]any
	arr    = []any
	op     string
	ref    struct{ num, gen int }
	stream struct {
		dict dict
		data []byte
	}
	page struct {
		ref  ref
		text string
		runs []Run
	}
	lexer struct {
		b, key []byte
		pos    int
	}
	Reader struct {
		Title  string
		Pages  int
		b, key []byte
		xref   map[int][2]int
		cache  map[ref]any
		root   dict
	}
)

var (
	doiRe = regexp.MustCompile(`\b10\.\d{4,9}/[-._;/:a-zA-Z0-9]*[a-zA-Z0-9]`)
	win   = strings.NewReplacer("\x85", "...", "\x8d", "“", "\x8e", "”", "\x8f", "‘", "\x90", "’",
		"\x91", "‘", "\x92", "’", "\x93", "“", "\x94", "”", "\x95", "•", "\x96", "–", "\x97", "—")
	norm = strings.NewReplacer("â”", "—", "â€”", "—", "â“", "–", "â", "’",
		"", "©", "�", "", "\x00", "", "\x01", "")
)

func clean(s string) string {
	if !utf8.ValidString(s) {
		r, s2 := []rune{}, win.Replace(s)
		for i, c := range s2 {
			if c == utf8.RuneError {
				c = rune(s2[i])
			}
			r = append(r, c)
		}
		s = string(r)
	}
	return norm.Replace(s)
}

func Open(name string) (*Reader, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return New(b)
}

func New(b []byte) (_ *Reader, err error) {
	defer catch(&err)
	p := &Reader{b: b, xref: map[int][2]int{}, cache: map[ref]any{}}
	idx := bytes.LastIndex(p.b, []byte("startxref"))
	if idx < 0 {
		return nil, fmt.Errorf("startxref not found")
	}
	root, info, enc, id := any(nil), any(nil), any(nil), any(nil)
	for cur := toI((&lexer{b: p.b[idx+9:]}).val()); cur > 0; {
		tr := p.readXref(cur)
		root, cur = cmp.Or(root, tr["Root"]), toI(tr["Prev"])
		info, enc, id = cmp.Or(info, tr["Info"]), cmp.Or(enc, tr["Encrypt"]), cmp.Or(id, tr["ID"])
	}
	if e := p.dict(enc); toI(e["V"]) >= 4 {
		return nil, fmt.Errorf("unsupported pdf encryption: V%d", toI(e["V"]))
	} else if e != nil {
		k := md5.Sum(fmt.Appendf(nil, "(\xbfN^Nu\x8aAd\x00NV\xff\xfa\x01\b..\x00\xb6\xd0h>\x80/\f\xa9\xfedSiz%s%s%s",
			e["O"], binary.LittleEndian.AppendUint32(nil, uint32(toI(e["P"]))), toArr(id)[0]))
		p.key = k[:cmp.Or(toI(e["Length"])/8, 5)]
		for range toI(e["R"]) / 3 * 50 {
			k = md5.Sum(p.key)
		}
	}
	if p.root = p.dict(root); p.root == nil {
		return nil, fmt.Errorf("invalid pdf")
	}
	p.Title = strings.TrimSpace(textString(p.resolve(p.dict(info)["Title"])))
	return p, nil
}

func (p *Reader) Sections() (_ []Section, err error) {
	defer catch(&err)
	pages := p.pages(0)
	p.Pages = len(pages)
	cuts := p.cuts(pages)
	sections, texts, title, start := []Section{}, []string{}, "", 1
	flush := func() {
		if t := strings.TrimSpace(strings.Join(texts, "\n\n")); t != "" || title != "" {
			sections = append(sections, Section{cmp.Or(title, "Front Matter"), t, start})
		}
	}
	for i, pg := range pages {
		if t, ok := cuts[pg.ref]; ok || len(cuts) == 0 {
			flush()
			texts, title, start = nil, cmp.Or(t, fmt.Sprintf("Page %d", i+1)), i+1
		}
		texts = append(texts, pg.text)
	}
	flush()
	return sections, nil
}

func (p *Reader) cuts(pages []page) map[ref]string {
	known, cuts := map[ref]bool{}, map[ref]string{}
	for _, pg := range pages {
		known[pg.ref] = true
	}
	add := func(r ref, title string) {
		if title != "" && r != (ref{}) && known[r] &&
			!slices.Contains(strings.Split(cuts[r], " › "), title) {
			cuts[r] = strings.TrimPrefix(cuts[r]+" › "+title, " › ")
		}
	}
	p.outline(p.dict(p.root["Outlines"])["First"], p.dests(), map[ref]bool{}, add)
	if len(cuts) == 0 {
		p.printedTOC(pages, add)
	}
	return cuts
}

func (p *Reader) dests() map[string]any {
	names := map[string]any{}
	for _, r := range []any{p.root["Dests"], p.dict(p.root["Names"])["Dests"]} {
		p.tree(r, func(d dict) {
			maps.Copy(names, d)
			for i, n := 0, toArr(p.resolve(d["Names"])); i+1 < len(n); i += 2 {
				names[toS(n[i])] = n[i+1]
			}
		})
	}
	return names
}

func (p *Reader) outline(o any, names map[string]any, seen map[ref]bool, add func(ref, string)) {
	for r, ok := o.(ref); ok && !seen[r]; r, ok = o.(ref) {
		seen[r] = true
		item := p.dict(r)
		v := cmp.Or(item["Dest"], item["A"])
		for range 5 {
			if d := p.dict(v); d["D"] != nil {
				v = d["D"]
			} else if s := toS(v); s != "" {
				v = names[s]
			} else if a := toArr(p.resolve(v)); len(a) > 0 {
				v = a[0]
			} else {
				break
			}
		}
		dst, _ := v.(ref)
		add(dst, textString(p.resolve(item["Title"])))
		p.outline(item["First"], names, seen, add)
		o = item["Next"]
	}
}

func (p *Reader) printedTOC(pages []page, add func(ref, string)) {
	labels := p.labels(len(pages))
	entries, inTOC, last := []page{}, false, 0
	for i := 0; i < min(len(pages), 40); i++ {
		count, pending := 0, ""
		for _, line := range strings.Split(pages[i].text, "\n") {
			f := strings.Fields(line)
			if len(f) == 0 {
				continue
			} else if n, err := strconv.Atoi(f[len(f)-1]); err == nil && n > 0 && n >= last {
				title := strings.TrimRight(cmp.Or(strings.Join(f[:len(f)-1], " "), pending), " .-_")
				if len(title) > 2 {
					count, last, pending = count+1, n, ""
					if pg := labels[n]; pg > 0 {
						entries = append(entries, page{ref: pages[pg-1].ref, text: title})
					}
				}
			} else if len(line) > 2 {
				pending = line
			}
		}
		inTOC = inTOC || count >= 3
		if !inTOC {
			entries, last = nil, 0
		} else if count == 0 {
			break
		}
	}
	for _, e := range entries[:len(entries)*min(1, len(entries)/2)] {
		add(e.ref, e.text)
	}
}

func (p *Reader) labels(count int) map[int]int {
	ranges, labels := map[int]dict{}, map[int]int{}
	p.tree(p.root["PageLabels"], func(d dict) {
		for i, n := 0, toArr(p.resolve(d["Nums"])); i+1 < len(n); i += 2 {
			ranges[toI(n[i])] = p.dict(n[i+1])
		}
	})
	d, start := dict(nil), 0
	for i := range count {
		if next, ok := ranges[i]; ok {
			d, start = next, i
		}
		label, style := toS(d["P"]), toS(d["S"])
		if style == "D" {
			label += strconv.Itoa(i - start + cmp.Or(toI(d["St"]), 1))
		} else if style != "" {
			continue
		}
		if n, err := strconv.Atoi(label); err == nil && n > 0 && labels[n] != 0 {
			labels[n] = -1
		} else if err == nil && n > 0 {
			labels[n] = i + 1
		}
	}
	return labels
}

func (p *Reader) tree(root any, f func(dict)) {
	for q, d := []any{root}, dict(nil); len(q) > 0; {
		q, d = q[:len(q)-1], p.dict(q[len(q)-1])
		f(d)
		q = append(q, toArr(p.resolve(d["Kids"]))...)
	}
}

func (p *Reader) DOI() string {
	defer func() { recover() }()
	return doiRe.FindString(p.pages(1)[0].text)
}

func (p *Reader) Runs() (_ [][]Run, err error) {
	defer catch(&err)
	runs := [][]Run{}
	for _, pg := range p.pages(0) {
		runs = append(runs, pg.runs)
	}
	return runs, nil
}

func catch(err *error) {
	if e := recover(); e != nil {
		*err = fmt.Errorf("pdf: %v", e)
	}
}

func (p *Reader) pages(limit int) []page {
	pages := []page{}
	var walk func(any, any, any)
	walk = func(o, res, box any) {
		d := p.dict(o)
		res, box = cmp.Or(d["Resources"], res), cmp.Or(d["CropBox"], d["MediaBox"], box)
		if kids := toArr(p.resolve(d["Kids"])); len(kids) > 0 {
			for _, k := range kids {
				walk(k, res, box)
			}
		} else if d != nil && (limit == 0 || len(pages) < limit) {
			r, _ := o.(ref)
			text, runs := p.pageText(d, res, box)
			pages = append(pages, page{r, text, runs})
		}
	}
	walk(p.root["Pages"], nil, nil)
	return pages
}

func (p *Reader) pageText(d dict, res, box any) (string, []Run) {
	data, contents := []byte{}, p.resolve(d["Contents"])
	for _, item := range append(toArr(contents), contents) {
		if s, _ := p.resolve(item).(*stream); s != nil {
			data = append(append(data, s.data...), ' ')
		}
	}
	type font struct {
		decode func(string) string
		widths map[int]float64
		dw     float64
		step   int
	}
	type state struct {
		font                 *font
		size, cs, ws, hs, tr float64
		ctm                  [6]float64
	}
	fonts := map[string]*font{}
	for name, fr := range p.dict(p.dict(res)["Font"]) {
		f, ff := p.dict(fr), &font{win.Replace, map[int]float64{}, 500, 1}
		d := p.dict(append(toArr(p.resolve(f["DescendantFonts"])), nil)[0])
		if d != nil {
			ff.dw, ff.step = cmp.Or(toF(d["DW"]), 1000), 2
		}
		w := append(arr{f["FirstChar"], p.resolve(f["Widths"])}, toArr(p.resolve(d["W"]))...)
		for i := 0; i+1 < len(w); i += 2 {
			c, a := toI(w[i]), toArr(p.resolve(w[i+1]))
			if a == nil && w[i+1] != nil && i+2 < len(w) {
				a, i = slices.Repeat(arr{w[i+2]}, max(0, toI(w[i+1])-c+1)), i+1
			}
			for j, v := range a {
				ff.widths[c+j] = toF(p.resolve(v))
			}
		}
		if tu, _ := p.resolve(f["ToUnicode"]).(*stream); tu != nil {
			ff.decode = parseCMap(tu.data, ff.step)
		}
		fonts[name] = ff
	}
	st, stack := state{font: &font{win.Replace, nil, 500, 1}, size: 10, hs: 100, ctm: [6]float64{1, 0, 0, 1}}, []state{}
	mb, runs := [4]float64{}, []Run{}
	for i, v := range toArr(p.resolve(box)) {
		mb[i%4] = toF(p.resolve(v))
	}
	l, out, ops := &lexer{b: data}, bytes.Buffer{}, arr{}
	x, y, lastX, lastY, lineX, lastCS, lastN := 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0
	space, mat := true, [4]float64{1, 0, 0, 1}
	run := func(txt string, x0, x1, y, h float64) Run {
		c, up := st.ctm, math.Copysign(h, mat[3])
		at := func(x, y float64) (float64, float64) {
			return c[0]*x + c[2]*y + c[4] - mb[0], mb[3] - (c[1]*x + c[3]*y + c[5])
		}
		X0, Y0 := at(x0, y-0.2*up)
		X1, Y1 := at(x1, y+0.8*up)
		return Run{clean(txt), min(X0, X1), min(Y0, Y1), math.Abs(X1 - X0), math.Abs(Y1 - Y0)}
	}
	put := func(c byte) {
		if b := out.Bytes(); len(b) > 0 && b[len(b)-1] != c && (c == '\n' || b[len(b)-1] != '\n') {
			out.WriteByte(c)
		}
	}
	for v, ok := l.next(); ok; v, ok = l.next() {
		t, isOp := v.(op)
		if !isOp {
			ops = append(ops, v)
			continue
		}
		f, size, cs, hs, matScale := st.font, st.size, st.cs, st.hs/100, math.Hypot(mat[0], mat[1])
		o := append(ops, make(arr, 6)...)
		if t == "T*" || t == "'" || t == "\"" {
			y, x, lastX = y-max(size, matScale)*1.2, lineX, 0
		}
		switch t {
		case "q":
			stack = append(stack, st)
		case "Q":
			if len(stack) > 0 {
				st, stack = stack[len(stack)-1], stack[:len(stack)-1]
			}
		case "cm":
			c, m := st.ctm, [6]float64{}
			for i := range m {
				m[i] = toF(o[i])
			}
			st.ctm = [6]float64{m[0]*c[0] + m[1]*c[2], m[0]*c[1] + m[1]*c[3], m[2]*c[0] + m[3]*c[2],
				m[2]*c[1] + m[3]*c[3], m[4]*c[0] + m[5]*c[2] + c[4], m[4]*c[1] + m[5]*c[3] + c[5]}
		case "Tc", "Tw", "Tz", "Tr":
			*map[op]*float64{"Tc": &st.cs, "Tw": &st.ws, "Tz": &st.hs, "Tr": &st.tr}[t] = toF(o[0])
		case "BT":
			x, y, lineX, mat, space = 0, 0, 0, [4]float64{1, 0, 0, 1}, true
		case "TD", "Td":
			lineX, y = lineX+toF(o[0])*mat[0]+toF(o[1])*mat[2], y+toF(o[0])*mat[1]+toF(o[1])*mat[3]
			x, space = lineX, st.tr != 3 || len(f.widths) > 0
		case "Tf":
			st.font = cmp.Or(fonts[toS(o[0])], &font{win.Replace, nil, 500, 1})
			st.size = cmp.Or(max(toF(o[1]), 0), st.size)
		case "Tm":
			mat = [4]float64{toF(o[0]), toF(o[1]), toF(o[2]), toF(o[3])}
			x, y, lineX, space = toF(o[4]), toF(o[5]), toF(o[4]), true
		case "Tj", "TJ", "'", "\"":
			gap := max(size, matScale) * 0.35
			if len(f.widths) > 0 {
				gap = size * matScale * math.Abs(hs) * 0.15
			}
			tracking := max(lastCS, 0)
			if lastN == 1 {
				tracking = min(tracking, max(cs*mat[0]*hs, 0))
			}
			if len(ops) == 0 {
				break
			} else if out.Len() > 0 && math.Abs(lastY-y) > 3 {
				put('\n')
				lastX = 0
			} else if space && lastX > 0 && x > lastX-lastCS+tracking+gap {
				put(' ')
			}
			shown := ops[len(ops)-1:]
			if t == "TJ" {
				shown = toArr(shown[0])
			}
			gaps, gapLimit, txts := []float64{}, 120.0, ""
			for i, el := range shown {
				if s, ok := el.(string); ok {
					txt, x0 := f.decode(s), x
					n, advance := len(s)/f.step, 0.0
					for i := 0; i+f.step <= len(s); i += f.step {
						advance += cmp.Or(f.widths[be([]byte(s[i:i+f.step]))], f.dw) / 1000
					}
					shown[i] = txt
					x += (advance*size + float64(n)*cs + float64(strings.Count(txt, " "))*st.ws) * mat[0] * hs
					lastX, lastCS, lastN = x, cs*mat[0]*hs, n
					txts += txt
					if strings.TrimSpace(txt) != "" {
						runs = append(runs, run(txt, x0, x, y, size*matScale))
					}
				} else if n, ok := el.(float64); ok {
					x -= n * size * mat[0] * hs / 1000
					gaps = append(gaps, -n+min(cs, 0)*1000/size)
				}
			}
			slices.Sort(gaps)
			if strings.ContainsAny(txts, " \t\n") && len(gaps) >= 8 &&
				utf8.RuneCountInString(txts) <= 2*len(gaps) && gaps[len(gaps)/2] >= 120 {
				gapLimit = max(600, 3*gaps[len(gaps)/2])
			}
			for _, el := range shown {
				if s, ok := el.(string); ok {
					out.WriteString(s)
				} else if -toF(el)+min(cs, 0)*1000/size >= gapLimit {
					put(' ')
				}
			}
			lastY = y
		}
		ops = ops[:0]
	}
	return clean(strings.TrimSpace(out.String())), runs
}

func parseCMap(data []byte, step int) func(string) string {
	m, l := map[uint32]string{}, &lexer{b: data}
	for v, ok := l.next(); ok; v, ok = l.next() {
		if v != op("beginbfchar") && v != op("beginbfrange") {
			continue
		}
		for c, ok := l.next(); ok && c != op("endbfchar") && c != op("endbfrange"); c, ok = l.next() {
			start, end, dst := code(c), code(c), l.val()
			if v == op("beginbfrange") {
				end, dst = code(dst), l.val()
			}
			for i := uint32(0); start+i <= end; i++ {
				r, a := []rune(utf16BE(toS(dst))), toArr(dst)
				if int(i) < len(a) {
					r = []rune(utf16BE(toS(a[i])))
				} else if len(r) > 0 {
					r[len(r)-1] += rune(i)
				}
				m[start+i] = string(r)
			}
		}
	}
	return func(s string) string {
		sb := strings.Builder{}
		for i := 0; i+step <= len(s); i += step {
			c := uint32(s[i])<<(8*(step-1)) | uint32(s[i+step-1])
			if u, ok := m[c]; ok {
				sb.WriteString(u)
			} else if b := s[i+step-1]; b > 0 {
				sb.WriteByte(b)
			}
		}
		return sb.String()
	}
}

func (p *Reader) readXref(off int) dict {
	if off >= len(p.b) {
		return nil
	} else if l := (&lexer{b: p.b[off:]}); l.val() == op("xref") {
		for t := l.val(); t != nil && t != op("trailer"); t = l.val() {
			start, cnt := toI(t), toI(l.val())
			for i := range cnt {
				o, _, typ := l.val(), l.val(), l.val()
				if typ == op("n") && p.xref[start+i] == [2]int{} {
					p.xref[start+i] = [2]int{0, toI(o)}
				}
			}
		}
		return p.dict(l.val())
	}
	stm, _ := p.readObjectAt(off).(*stream)
	if stm == nil {
		return nil
	}
	idx, w, pos := append(toArr(stm.dict["Index"]), 0.0, stm.dict["Size"]), toArr(stm.dict["W"]), 0
	w0, w1, row := toI(w[0]), toI(w[1]), toI(w[0])+toI(w[1])+toI(w[2])
	for s := 0; s+1 < len(idx); s += 2 {
		num, end := toI(idx[s]), toI(idx[s])+toI(idx[s+1])
		for ; num < end && pos+row <= len(stm.data); num, pos = num+1, pos+row {
			r := stm.data[pos : pos+row]
			f0, f1, f2 := be(r[:w0]), be(r[w0:w0+w1]), be(r[w0+w1:])
			if p.xref[num] != [2]int{} {
				continue
			} else if f0 == 1 || w0 == 0 {
				p.xref[num] = [2]int{0, f1}
			} else if f0 == 2 {
				p.xref[num] = [2]int{f1, f2}
			}
		}
	}
	return stm.dict
}

func (p *Reader) resolve(o any) (res any) {
	r, ok := o.(ref)
	if !ok {
		return o
	} else if v, ok := p.cache[r]; ok {
		return v
	} else if loc := p.xref[r.num]; loc[0] == 0 && loc[1] > 0 {
		res = p.readObjectAt(loc[1])
	} else if loc[0] > 0 {
		if stm, _ := p.resolve(ref{loc[0], 0}).(*stream); stm != nil {
			l := &lexer{b: stm.data}
			for range loc[1]*2 + 1 {
				l.val()
			}
			res = (&lexer{b: stm.data[toI(stm.dict["First"])+toI(l.val()):]}).val()
		}
	}
	p.cache[r] = res
	return
}

func (p *Reader) readObjectAt(off int) any {
	if off >= len(p.b) {
		return nil
	}
	l := &lexer{b: p.b[off:]}
	num, gen, _ := toI(l.val()), toI(l.val()), l.val()
	l.key = append(p.key[:len(p.key):len(p.key)], byte(num), byte(num>>8), byte(num>>16), byte(gen), byte(gen>>8))
	v := l.val()
	d, ok := v.(dict)
	if !ok || l.val() != op("stream") {
		return v
	}
	l.pos += len(l.b[l.pos:]) - len(bytes.TrimLeft(l.b[l.pos:], "\r\n"))
	start, length := off+l.pos, toI(p.resolve(d["Length"]))
	raw := l.crypt(bytes.Clone(p.b[start:min(len(p.b), start+length)]))
	if strings.Contains(fmt.Sprint(d["Filter"]), "FlateDecode") {
		if zr, err := zlib.NewReader(bytes.NewReader(raw)); err == nil {
			raw, _ = io.ReadAll(zr)
			zr.Close()
			dp := p.dict(d["DecodeParms"])
			if cols := max(1, toI(dp["Columns"])); toI(dp["Predictor"]) >= 10 {
				out := []byte{}
				for pos := 0; pos+1+cols <= len(raw); pos += 1 + cols {
					for i, b := range raw[pos+1 : pos+1+cols] {
						if raw[pos] == 1 && i > 0 {
							b += out[len(out)-1]
						} else if raw[pos] == 2 && len(out) >= cols {
							b += out[len(out)-cols]
						}
						out = append(out, b)
					}
				}
				raw = out
			}
		}
	}
	return &stream{d, raw}
}

func (l *lexer) val() any { v, _ := l.next(); return v }

func (l *lexer) next() (any, bool) {
	if l.skip(); l.pos >= len(l.b) {
		return nil, false
	}
	switch l.b[l.pos] {
	case '(':
		return l.literal(), true
	case '<':
		if l.pos++; l.pos == len(l.b) || l.b[l.pos] != '<' {
			return l.hex(), true
		}
		l.pos++
		d := dict{}
		for k, ok := l.next(); ok && k != op(">"); k, ok = l.next() {
			if name, _ := k.(string); name != "" {
				d[name] = l.val()
			}
		}
		l.pos = min(len(l.b), l.pos+1)
		return d, true
	case '[':
		l.pos++
		a := arr{}
		for v, ok := l.next(); ok && v != op("]"); v, ok = l.next() {
			a = append(a, v)
		}
		return a, true
	case '/':
		l.pos++
		return l.word(), true
	}
	w := l.word()
	f, err := strconv.ParseFloat(w, 64)
	switch {
	case w == "null":
		return nil, true
	case w == "true" || w == "false":
		return w == "true", true
	case err != nil:
		return op(w), true
	}
	save := l.pos
	if gen, err := strconv.Atoi(l.word()); err == nil && l.word() == "R" {
		return ref{int(f), gen}, true
	}
	l.pos = save
	return f, true
}

func (l *lexer) skip() {
	for comment := false; l.pos < len(l.b); l.pos++ {
		if c := l.b[l.pos]; c == '%' || c == '\r' || c == '\n' {
			comment = c == '%'
		} else if c > ' ' && !comment {
			return
		}
	}
}

func (l *lexer) word() string {
	l.skip()
	s := l.pos
	for ; l.pos < len(l.b) && l.b[l.pos] > ' ' &&
		strings.IndexByte("()<>[]{}/%", l.b[l.pos]) < 0; l.pos++ {
	}
	if l.pos == s && l.pos < len(l.b) {
		l.pos++
	}
	return string(l.b[s:l.pos])
}

func (l *lexer) literal() string {
	b := []byte{}
	for d := 1; l.pos+1 < len(l.b); {
		l.pos++
		c := l.b[l.pos]
		if c == '(' {
			d++
		} else if c == ')' {
			if d--; d == 0 {
				l.pos++
				return string(l.crypt(b))
			}
		} else if c == '\\' {
			if l.pos++; l.pos >= len(l.b) {
				break
			}
			c = l.b[l.pos]
			if i := strings.IndexByte("nrtbf", c); i >= 0 {
				c = "\n\r\t\b\f"[i]
			} else if c == '\n' || c == '\r' {
				continue
			} else if c >= '0' && c <= '7' {
				c -= '0'
				for j := 0; j < 2 && l.pos+1 < len(l.b) && l.b[l.pos+1] >= '0' && l.b[l.pos+1] <= '7'; j++ {
					l.pos++
					c = c<<3 | (l.b[l.pos] - '0')
				}
			}
		}
		b = append(b, c)
	}
	l.pos = len(l.b)
	return string(l.crypt(b))
}

func (l *lexer) hex() string {
	rest := l.b[l.pos:]
	n := cmp.Or(bytes.IndexByte(rest, '>')+1, len(rest)+1)
	h := strings.Join(strings.Fields(string(rest[:n-1])), "") + "0"
	b, _ := hex.DecodeString(h[:len(h)/2*2])
	l.pos += min(n, len(rest))
	return string(l.crypt(b))
}

func (l *lexer) crypt(b []byte) []byte {
	if k := md5.Sum(l.key); len(l.key) > 5 {
		c, _ := rc4.NewCipher(k[:min(len(l.key), 16)])
		c.XORKeyStream(b, b)
	}
	return b
}

func textString(v any) string {
	s := toS(v)
	if len(s) >= 2 && len(s)%2 == 0 && s[0] == 0xFE && s[1] == 0xFF {
		s = utf16BE(s[2:])
	}
	return clean(s)
}

func utf16BE(s string) string {
	u := make([]uint16, 0, len(s)/2+1)
	for i := 0; i < len(s); i += 2 {
		u = append(u, uint16(code(s[i:min(i+2, len(s))])))
	}
	return string(utf16.Decode(u))
}

func code(v any) uint32 { return uint32(be([]byte(toS(v)))) }

func be(b []byte) (v int) {
	for _, x := range b {
		v = v<<8 | int(x)
	}
	return
}

func (p *Reader) dict(v any) dict { d, _ := p.resolve(v).(dict); return d }

func toArr(v any) (a arr) { a, _ = v.(arr); return }
func toI(v any) int       { return int(toF(v)) }
func toF(v any) float64   { f, _ := v.(float64); return f }
func toS(v any) string    { s, _ := v.(string); return s }

func LocateQuote(pages [][]Run, quote string) (int, []Run, error) {
	letter := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }
	type at struct {
		r    rune
		run  *Run
		i, n int
	}
	q, page, found, matches := slices.DeleteFunc([]rune(quote), func(r rune) bool { return !letter(r) }),
		0, []at{}, 0
	if len(q) == 0 {
		return 0, nil, errors.New("empty quote")
	}
	for p, runs := range pages {
		ats := []at{}
		for j := range runs {
			rs := []rune(runs[j].Text)
			for i, r := range rs {
				if letter(r) {
					ats = append(ats, at{r, &runs[j], i, len(rs)})
				}
			}
		}
		for i := 0; i+len(q) <= len(ats); i++ {
			if slices.EqualFunc(ats[i:i+len(q)], q, func(a at, r rune) bool { return a.r == r }) {
				page, found, matches = p, ats[i:i+len(q)], matches+1
			}
		}
	}
	if matches != 1 {
		return 0, nil, fmt.Errorf("%d matches", matches)
	}
	boxes, start := []Run{}, 0
	for k, a := range found {
		if k+1 < len(found) && found[k+1].run == a.run {
			continue
		}
		i0, l := found[start].i, len(boxes)-1
		b := Run{X: a.run.X + a.run.W*float64(i0)/float64(a.n), Y: a.run.Y,
			W: a.run.W * float64(a.i+1-i0) / float64(a.n), H: a.run.H}
		if start = k + 1; l >= 0 && math.Abs(boxes[l].Y-b.Y) < b.H/2 {
			x := min(boxes[l].X, b.X)
			boxes[l].X, boxes[l].W = x, max(boxes[l].X+boxes[l].W, b.X+b.W)-x
		} else {
			boxes = append(boxes, b)
		}
	}
	return page + 1, boxes, nil
}
