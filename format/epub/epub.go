package epub

import (
	"archive/zip"
	"bytes"
	"cmp"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/niklasfasching/x/soup"
	"golang.org/x/net/html"
)

type (
	Reader struct {
		Title string
		*zip.Reader
		opf     *soup.Node
		opfName string
	}
	Section = struct {
		Title, Text string
		Page        int
	}
	TOCEntry struct {
		Title, Path, Fragment string
		Page                  int
	}
)

func Open(name string) (*Reader, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return New(b)
}

func New(b []byte) (*Reader, error) {
	return NewReader(bytes.NewReader(b), int64(len(b)))
}

func NewReader(r io.ReaderAt, size int64) (*Reader, error) {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	remaining := uint64(128 << 20)
	for _, f := range z.File {
		if f.UncompressedSize64 > remaining {
			return nil, errors.New("EPUB exceeds 128 MiB uncompressed")
		}
		remaining -= f.UncompressedSize64
	}
	container, err := read(z, "META-INF/container.xml")
	if err != nil {
		return nil, err
	}
	opfName := container.First("rootfile").Attribute("full-path")
	opf, err := read(z, opfName)
	if err != nil {
		return nil, err
	}
	return &Reader{Title: opf.First(`metadata > dc\:title, metadata > title`).TrimmedText(), Reader: z, opf: opf, opfName: opfName}, nil
}

func (r *Reader) Sections() ([]Section, error) {
	z, opf, opfName := r.Reader, r.opf, r.opfName
	items, navPath := map[string]*soup.Node{}, ""
	for _, item := range opf.All("manifest > item") {
		items[item.Attribute("id")] = item
	}
	if nav := r.nav(); nav != nil {
		navPath, _ = resolve(opfName, nav.Attribute("href"))
	}
	spine, inSpine := []string{}, map[string]bool{}
	for _, ref := range opf.All("spine > itemref") {
		if item := items[ref.Attribute("idref")]; item != nil {
			if p, _ := resolve(opfName, item.Attribute("href")); p != "" && p != navPath {
				spine, inSpine[p] = append(spine, p), true
			}
		}
	}
	cuts := map[string][]TOCEntry{}
	for _, e := range r.TOC() {
		if inSpine[e.Path] {
			cuts[e.Path] = append(cuts[e.Path], e)
		}
	}
	sections := []Section{{}}
	for _, name := range spine {
		if doc, err := read(z, name); err == nil {
			appendSections(&sections, doc.First("body"), cuts[name])
		}
	}
	return sections, nil
}

func (r *Reader) Spine(index int) ([]byte, error) {
	if paths := r.SpinePaths(); index >= 0 && index < len(paths) {
		return fs.ReadFile(r, paths[index])
	}
	return nil, fs.ErrNotExist
}

func (r *Reader) SpinePaths() []string {
	items, paths := map[string]string{}, []string{}
	for _, item := range r.opf.All("manifest > item") {
		items[item.Attribute("id")], _ = resolve(r.opfName, item.Attribute("href"))
	}
	for _, ref := range r.opf.All("spine > itemref") {
		paths = append(paths, items[ref.Attribute("idref")])
	}
	return paths
}

func (r *Reader) TOC() []TOCEntry {
	nav, entries, pages := r.nav(), []TOCEntry{}, map[string]int{}
	if nav == nil {
		return entries
	}
	for i, p := range r.SpinePaths() {
		pages[p] = i + 1
	}
	tocName, _ := resolve(r.opfName, nav.Attribute("href"))
	toc, err := read(r, tocName)
	if err != nil {
		return entries
	}
	for _, link := range toc.All(`nav[epub\:type~=toc] > ol > li > a, navmap > navpoint > content`) {
		name, fragment := resolve(tocName, cmp.Or(link.Attribute("href"), link.Attribute("src")))
		title := cmp.Or(soup.AsNode(link.Parent).First("navlabel").TrimmedText(), link.TrimmedText())
		entries = append(entries, TOCEntry{title, name, fragment, pages[name]})
	}
	return entries
}

func (r *Reader) nav() *soup.Node {
	return cmp.Or(r.opf.First("manifest > item[properties~=nav]"),
		r.opf.First(`manifest > item[media-type="application/x-dtbncx+xml"]`))
}

func appendSections(sections *[]Section, body *soup.Node, cuts []TOCEntry) {
	targets, cutIdx, items := make([]*soup.Node, len(cuts)), make([]int, len(cuts)), []string{}
	for i, c := range cuts {
		cutIdx[i] = -1
		if c.Fragment != "" {
			targets[i] = cmp.Or(body.First(`[id="`+c.Fragment+`"]`), body.First(`a[name="`+c.Fragment+`"]`))
		}
	}
	var walk func(*soup.Node)
	walk = func(n *soup.Node) {
		if n == nil {
			return
		}
		for i, t := range targets {
			if (t == nil && n == body) || (t != nil && t == n && cutIdx[i] < 0) {
				cutIdx[i] = len(items)
			}
		}
		hn := soup.AsHTMLNode(n)
		if hn.Type == html.TextNode {
			items = append(items, hn.Data)
		} else if hn.Data == "script" || hn.Data == "style" {
			return
		} else if hn.Data == "br" {
			items = append(items, "\n")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.PrevSibling != nil && c.Type == html.ElementNode && c.PrevSibling.Type != html.TextNode {
				items = append(items, " ")
			}
			walk(soup.AsNode(c))
		}
	}
	walk(body)

	parts, end := make([]string, len(cuts)+1), len(items)
	for i := len(cuts) - 1; i >= 0; i-- {
		if start := max(0, cutIdx[i]); start < end {
			parts[i+1], end = soup.Trimmed(strings.Join(items[start:end], "")), start
		}
	}
	parts[0] = soup.Trimmed(strings.Join(items[:end], ""))

	for i, part := range parts {
		if i > 0 {
			cur := &(*sections)[len(*sections)-1]
			if isStub(*cur) {
				cur.Title = strings.TrimPrefix(cur.Title+" › "+cuts[i-1].Title, " › ")
			} else {
				*sections = append(*sections, Section{Title: cuts[i-1].Title, Page: cuts[i-1].Page})
			}
		}
		cur := &(*sections)[len(*sections)-1]
		cur.Text = strings.TrimSpace(cur.Text + "\n" + part)
	}
}

func isStub(s Section) bool {
	t := strings.TrimSpace(s.Text)
	if t == "" {
		return true
	} else if len(t) >= 200 {
		return false
	}
	for _, w := range strings.Fields(strings.ToLower(s.Title)) {
		t = strings.ReplaceAll(strings.ToLower(t), strings.Trim(w, "….-_"), "")
	}
	return strings.Trim(t, " \t\r\n-_:—·•\u00a0/,.;'\"()[]{}") == ""
}

func read(fsys fs.FS, name string) (*soup.Node, error) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, err
	}
	return soup.ParseXHTML(bytes.NewReader(b))
}

func resolve(base, href string) (string, string) {
	if u, err := url.Parse(href); err == nil && !u.IsAbs() {
		return path.Join(path.Dir(base), u.Path), u.Fragment
	}
	return "", ""
}
