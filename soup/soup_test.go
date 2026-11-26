package soup

import (
	"strings"
	"testing"
)

func TestSoup(t *testing.T) {
	d := MustParse(strings.NewReader(`<ul><li>foo</li><li>bar</li></ul>`))
	if actual := d.All("li").Text("\n"); actual != "foo\nbar" {
		t.Errorf("Got %s, expected foo\\nbar", actual)
	}

}

func TestParseXHTML(t *testing.T) {
	d, err := ParseXHTML(strings.NewReader(`<html><head><title/></head><body><p>a<br/>b</p><script src="s.js"/><p>c</p></body></html>`))
	if got := d.First("body").TrimmedText(); err != nil || got != "a\nb c" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestText(t *testing.T) {
	for _, tc := range []struct {
		html, sel, want string
	}{
		{`<p>a</p><p>b</p>`, "body", "a b"},
		{`<p>a</p><!-- c --><p>b</p>`, "body", "a b"},
		{`<table><tr><td>a</td><td>b</td></tr></table>`, "table", "a b"},
		{`<p>a<i>b</i>c</p>`, "p", "abc"},
		{`<p><b>12</b>:<b>00</b></p>`, "p", "12:00"},
		{`<p>a<br>b</p>`, "p", "a\nb"},
		{`<div>a<script>x()</script><style>p {}</style>b</div>`, "div", "ab"},
		{`<script>x()</script>`, "script", "x()"},
		{`<p>a</p>`, "span", ""},
		{`<p>a  b</p>`, "p", "a b"},
		{"<pre>a\n  b</pre>", "pre", "a\nb"},
		{"<p> a \n b </p>", "p", "a\nb"},
		{"<p>a&nbsp;&nbsp;b\tc</p>", "p", "a b c"},
		{"<p>a&nbsp;\n&nbsp;b</p>", "p", "a\nb"},
	} {
		d := MustParse(strings.NewReader(tc.html))
		if got := d.First(tc.sel).TrimmedText(); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.html, got, tc.want)
		}
	}
}
