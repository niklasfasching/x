package fts

import (
	"cmp"
	"io"
	"strings"

	"golang.org/x/net/html"
)

func HTMLSnippet(nCtx, nMax int, sDel, eDel, ell, text string, idxs [][2]int) string {
	return snippet(nCtx, nMax, sDel, eDel, ell, text, idxs, htmlText)
}

func PlainSnippet(nCtx, nMax int, sDel, eDel, ell, text string, idxs [][2]int) string {
	return snippet(nCtx, nMax, sDel, eDel, ell, text, idxs,
		func(text string, cb func(int, string) error) error { return cb(0, text) })
}

func snippet(nCtx, nMax int, sDel, eDel, ell, text string, idxs [][2]int,
	scan func(string, func(int, string) error) error) string {
	if len(idxs) == 0 || len(text) == 0 {
		return ""
	}
	ts := map[int]bool{}
	if nMax != -1 && len(idxs) > nMax {
		idxs = idxs[:nMax]
	}
	for _, m := range idxs {
		for i := 0; i < m[1]; i++ {
			ts[m[0]+i] = true
		}
	}
	w, t, i, end, prev := &strings.Builder{}, 0, 0, -1, -1
	scan(text, func(off int, s string) error {
		j := 0
		for {
			m := tokenRe.FindStringIndex(s[j:])
			if m == nil {
				break
			}
			m[0], m[1] = m[0]+j, m[1]+j
			for i < len(idxs) && t >= idxs[i][0]-nCtx {
				end, i = max(end, idxs[i][0]+idxs[i][1]+nCtx), i+1
			}
			if t < end {
				gap := prev != -1 && t > prev+1
				if prev != -1 && ts[prev] && (gap || !ts[t]) {
					w.WriteString(eDel)
				}
				if gap {
					w.WriteString(ell)
				} else if prev != -1 {
					w.WriteString(html.EscapeString(cmp.Or(s[j:m[0]], " ")))
				}
				if ts[t] && (prev == -1 || gap || !ts[prev]) {
					w.WriteString(sDel)
				}
				w.WriteString(s[m[0]:m[1]])
				prev = t
			} else if i >= len(idxs) {
				return io.EOF
			}
			j, t = m[1], t+1
		}
		return nil
	})
	if prev != -1 && ts[prev] {
		w.WriteString(eDel)
	}
	return w.String()
}

func NewHTMLSnippetProcessor(nTokenContext, nMaxOccurences int, startDelim, endDelim, ellipsis string) Processor {
	return func(htmlText, _ string, idxs [][2]int) string {
		return HTMLSnippet(nTokenContext, nMaxOccurences, startDelim, endDelim, ellipsis, htmlText, idxs)
	}
}
