package epub

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type TextPos struct {
	Raw, Col int
	Rune     rune
	Node     string
}

var blockTags = []string{"h1", "h2", "h3", "h4", "h5", "h6", "p", "li", "div", "br", "blockquote",
	"ul", "ol", "figure", "fieldset", "caption"}

var hiddenTags = []string{"head", "style", "script", "title", "rp"}

func isWS(r rune) bool { return r == ' ' || r == '\r' || r == '\n' || r == '\t' }

func TextPositions(xhtml []byte, prefix string) ([]TextPos, error) {
	type elem struct {
		path          string
		block, hidden bool
		texts         int
		children      map[string]int
	}
	d := xml.NewDecoder(bytes.NewReader(xhtml))
	d.Strict, d.AutoClose, d.Entity = false, xml.HTMLAutoClose, xml.HTMLEntity
	ps, stack, raw := []TextPos{}, []*elem{}, 0
	for {
		t, err := d.Token()
		if err == io.EOF {
			return ps, nil
		} else if err != nil {
			return nil, err
		}
		switch t := t.(type) {
		case xml.StartElement:
			if name := t.Name.Local; len(stack) > 0 {
				top := stack[len(stack)-1]
				top.children[name]++
				stack = append(stack, &elem{
					path:     fmt.Sprintf("%s/%s[%d]", top.path, name, top.children[name]),
					block:    slices.Contains(blockTags, name),
					hidden:   top.hidden || slices.Contains(hiddenTags, name),
					children: map[string]int{},
				})
			} else if name == "body" {
				stack = append(stack, &elem{path: prefix, block: true, children: map[string]int{}})
			}
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) == 0 || stack[len(stack)-1].hidden {
				continue
			}
			top, s := stack[len(stack)-1], string(t)
			if top.block && top.texts == 0 && len(top.children) == 0 && strings.TrimFunc(s, isWS) == "" {
				raw += utf8.RuneCountInString(s)
				continue
			}
			top.texts++
			node, col, ws := fmt.Sprintf("%s/text()[%d]", top.path, top.texts), 0, false
			for _, r := range s {
				if !isWS(r) {
					ps = append(ps, TextPos{raw, col, r, node})
				}
				if !(isWS(r) && ws) {
					col++
				}
				raw, ws = raw+1, isWS(r)
			}
		}
	}
}

func XPointers(ps []TextPos, start, end int) (string, string, bool) {
	i := sort.Search(len(ps), func(i int) bool { return ps[i].Raw >= start })
	j := sort.Search(len(ps), func(i int) bool { return ps[i].Raw >= end }) - 1
	if i > j {
		return "", "", false
	}
	return fmt.Sprintf("%s.%d", ps[i].Node, ps[i].Col),
		fmt.Sprintf("%s.%d", ps[j].Node, ps[j].Col+1), true
}

func Offsets(ps []TextPos, pos0, pos1 string) (int, int, bool) {
	find := func(pos string, d int) int {
		k := strings.LastIndexByte(pos, '.')
		col, err := strconv.Atoi(pos[k+1:])
		node := pos[:max(k, 0)]
		return slices.IndexFunc(ps,
			func(p TextPos) bool { return err == nil && p.Node == node && p.Col+d == col })
	}
	i, j, k := find(pos0, 0), find(pos1, 1), find(pos1, 0)
	if i < 0 || j < 0 && k < 0 {
		return 0, 0, false
	} else if j >= 0 {
		return ps[i].Raw, ps[j].Raw + 1, true
	}
	return ps[i].Raw, ps[k].Raw, true
}

func PositionOffset(ps []TextPos, pos string) (int, bool) {
	if start, _, ok := Offsets(ps, pos, pos); ok {
		return start, true
	}
	node, _, _ := strings.Cut(pos, ".")
	i := slices.IndexFunc(ps,
		func(p TextPos) bool { return p.Node == node || strings.HasPrefix(p.Node, node+"/") })
	if i < 0 {
		return 0, false
	}
	return ps[i].Raw, true
}

func LocateQuote(chapter func(int) []TextPos, spines int, quote string) (string, string, error) {
	skip := func(r rune) bool { return unicode.IsSpace(r) || r == '­' }
	fold := func(r rune) rune {
		switch r {
		case '‘', '’', '‚', '‛', '′':
			return '\''
		case '“', '”', '„', '‟', '″':
			return '"'
		}
		return r
	}
	rs, pos0, pos1, matches := slices.DeleteFunc([]rune(quote), skip), "", "", 0
	if len(rs) == 0 {
		return "", "", errors.New("empty quote")
	}
	for spine := range spines {
		all := chapter(spine)
		ps := slices.DeleteFunc(slices.Clone(all), func(p TextPos) bool { return skip(p.Rune) })
		for i := 0; i+len(rs) <= len(ps); i++ {
			if slices.EqualFunc(ps[i:i+len(rs)], rs, func(p TextPos, r rune) bool { return fold(p.Rune) == fold(r) }) {
				pos0, pos1, _ = XPointers(all, ps[i].Raw, ps[i+len(rs)-1].Raw+1)
				matches++
			}
		}
	}
	if matches != 1 {
		return "", "", fmt.Errorf("%d matches", matches)
	}
	return pos0, pos1, nil
}
