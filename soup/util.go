package soup

import (
	"regexp"
	"strings"
	"unsafe"

	"golang.org/x/net/html"
)

type Node html.Node
type Nodes []*Node

func AsHTMLNode(n *Node) *html.Node  { return (*html.Node)(n) }
func AsNode(n *html.Node) *Node      { return (*Node)(n) }
func AsNodes(ns *[]*html.Node) Nodes { return *(*[]*Node)(unsafe.Pointer(ns)) }

var whitespace = regexp.MustCompile(`[\s\p{Zs}]+`)

func appendText(w *strings.Builder, n *html.Node) {
	if n == nil {
		return
	} else if n.Type == html.TextNode {
		w.WriteString(n.Data)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch {
		case c.Type == html.TextNode:
			w.WriteString(c.Data)
		case c.Type != html.ElementNode || c.Data == "script" || c.Data == "style":
		case c.Data == "br":
			w.WriteString("\n")
		default:
			if c.PrevSibling != nil && c.PrevSibling.Type != html.TextNode {
				w.WriteString(" ")
			}
			appendText(w, c)
		}
	}
}

func Trimmed(s string) string {
	return whitespace.ReplaceAllStringFunc(strings.TrimSpace(s), func(ws string) string {
		if strings.Contains(ws, "\n") {
			return "\n"
		}
		return " "
	})
}
