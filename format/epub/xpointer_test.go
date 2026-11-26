package epub

import (
	"regexp"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestXPointers(t *testing.T) {
	hidden := regexp.MustCompile(`(?s)<!--.*?-->|<style.*?</style>|<[^>]*>`)
	for _, tc := range []struct {
		name, body, from, to string
		pos0, pos1           string
	}{
		{
			name: "nested inline",
			body: "\n  <p>Hello <b>big</b> world</p>\n",
			from: "big", to: "big",
			pos0: "/p[1]/b[1]/text()[1].0", pos1: "/p[1]/b[1]/text()[1].3",
		},
		{
			name: "across elements",
			body: "<p>Hello <b>big</b> world</p><p>Second para</p>",
			from: "world", to: "Second",
			pos0: "/p[1]/text()[2].1", pos1: "/p[2]/text()[1].6",
		},
		{
			name: "collapsed whitespace and entity",
			body: "<p>Second  \n para&amp;graph</p>",
			from: "para&graph", to: "para&graph",
			pos0: "/p[1]/text()[1].7", pos1: "/p[1]/text()[1].17",
		},
		{
			name: "leading whitespace node of block dropped",
			body: "<div>\n  <p>A</p>\n  tail</div>",
			from: "tail", to: "tail",
			pos0: "/div[1]/text()[1].1", pos1: "/div[1]/text()[1].5",
		},
		{
			name: "leading whitespace node of inline kept",
			body: "<p><span>\n  <b>A</b> tail</span></p>",
			from: "tail", to: "tail",
			pos0: "/p[1]/span[1]/text()[2].1", pos1: "/p[1]/span[1]/text()[2].5",
		},
		{
			name: "text directly in body",
			body: "lead <p>x</p> trail",
			from: "trail", to: "trail",
			pos0: "/text()[2].1", pos1: "/text()[2].6",
		},
		{
			name: "comment splits text node",
			body: "<p>ab<!-- c -->cd</p>",
			from: "cd", to: "cd",
			pos0: "/p[1]/text()[2].0", pos1: "/p[1]/text()[2].2",
		},
		{
			name: "hidden text is not counted",
			body: "<p>ab<style>p { x: y }</style>cd</p>",
			from: "cd", to: "cd",
			pos0: "/p[1]/text()[2].0", pos1: "/p[1]/text()[2].2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := "/body/DocFragment[3]/body"
			ps, err := TextPositions([]byte(`<?xml version="1.0"?><html><head><title>t</title></head><body>`+
				tc.body+`</body></html>`), prefix)
			if err != nil {
				t.Fatal(err)
			}
			visible := html.UnescapeString(hidden.ReplaceAllString(tc.body, ""))
			start := len([]rune(visible[:strings.Index(visible, tc.from)]))
			end := len([]rune(visible[:strings.LastIndex(visible, tc.to)+len(tc.to)]))
			pos0, pos1, ok := XPointers(ps, start, end)
			if !ok || pos0 != prefix+tc.pos0 || pos1 != prefix+tc.pos1 {
				t.Fatalf("xpointers %d-%d: %q %q", start, end, pos0, pos1)
			}
			start2, end2, ok := Offsets(ps, pos0, pos1)
			if !ok || start2 != start || end2 != end {
				t.Fatalf("offsets: %d-%d, want %d-%d", start2, end2, start, end)
			}
		})
	}
}
