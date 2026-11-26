package headless

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

type ExitErr int

var Colors = map[string]int{
	"none":   0,
	"red":    31,
	"green":  32,
	"yellow": 33,
	"blue":   34,
	"purple": 35,
	"cyan":   36,
	"grey":   37,
}

var SnapshotJS = `
((root = document.body) => {
  if (typeof root === "string") root = document.querySelector(root)
  if (!root) return ""
  const props = [
    "display", "color", "background-color",
    "font-size", "font-weight", "font-family",
    "padding", "margin", "gap",
    "flex-direction", "justify-content", "align-items",
    "grid-template-columns", "grid-template-rows",
    "position", "overflow", "text-align", "border",
    "opacity", "visibility",
  ]
  const el = document.createElement("div")
  el.setAttribute("style", "all:initial")
  document.body.append(el)
  const _rcs = getComputedStyle(el), cssInit = {}
  for (const p of props) cssInit[p] = _rcs.getPropertyValue(p)
  el.remove()
  function walk(el, depth, inherited) {
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return ""
    const cs = getComputedStyle(el), sv = [], next = {}
    for (const p of props) {
      const v = next[p] = cs.getPropertyValue(p)
      if (!v || v === inherited[p] || v === cssInit[p]) continue
      if (p === "border" && v.startsWith("0px")) continue
      sv.push(p + ":" + v)
    }
    let tag = el.tagName.toLowerCase()
    if (el.id) tag += "#" + el.id
    for (const c of el.classList) tag += "." + c
    const attrs = []
    if (el.href) attrs.push("href=" + el.getAttribute("href"))
    if (el.src) attrs.push("src=" + el.getAttribute("src"))
    if (el.alt) attrs.push('alt="' + el.alt + '"')
    const bounds = Math.round(r.x) + "," + Math.round(r.y) + " " +
      Math.round(r.width) + "x" + Math.round(r.height)
    let text = ""
    for (const n of el.childNodes) {
      if (n.nodeType === 3) text += n.textContent
    }
    text = text.replace(/\s+/g, " ").trim()
    let line = "  ".repeat(depth) + tag + " " + bounds
    if (attrs.length) line += " " + attrs.join(" ")
    if (sv.length) line += " " + sv.join(" ")
    if (text) line += ' "' + text + '"'
    let out = line + "\n"
    for (const child of el.children) out += walk(child, depth + 1, next)
    return out
  }
  const bcs = getComputedStyle(root), base = {}
  for (const p of props) base[p] = bcs.getPropertyValue(p)
  return walk(root, 0, base)
})`

var colorRegexp = regexp.MustCompile(`\bcolor\s*:\s*(\w+)\b`)
var modulePathRegexp = regexp.MustCompile("^(./|/|https?://)")

func (e ExitErr) Error() string { return fmt.Sprintf("exit code: %v", int(e)) }

func Colorize(args []any) string {
	if len(args) == 0 {
		return ""
	}
	raw, ok := args[0].(string)
	if !ok {
		return fmt.Sprintf("%v", args)
	}
	parts := strings.Split(raw, "%c")
	out := parts[0]
	for i, part := range parts[1:] {
		if len(args) > i+1 {
			colorString, _ := args[i+1].(string)
			if m := colorRegexp.FindStringSubmatch(colorString); m != nil {
				args[i+1] = ""
				out += fmt.Sprintf("\033[%dm", Colors[m[1]])
			}
		} else {
			out += fmt.Sprintf("\033[%dm", Colors["none"])
		}
		out += part
	}
	if len(parts) > 1 {
		out += fmt.Sprintf("\033[%dm", Colors["none"])
	}
	for _, a := range args[1:] {
		out += fmt.Sprintf(" %v", a)
	}
	return out
}

func TemplateHTML(code string, modules, args []string) string {
	argsBytes, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	html := "<!DOCTYPE html><html>\n<head>\n"
	html += fmt.Sprintf("<script>window.args = %s;</script>\n", string(argsBytes))
	html += `<script type="module" onerror="throw new Error('failed to import files')">` + "\n"
	for _, m := range modules {
		if !modulePathRegexp.MatchString(m) {
			m = "./" + m
		}
		html += fmt.Sprintf(`import "%s";`, m) + "\n"
	}
	html += "</script>\n"
	if code != "" {
		html += fmt.Sprintf(`<script type="module">%s</script>`, "\n"+code+"\n")
	}
	return html + "</head>\n</html>"
}

func FormatException(m json.RawMessage) string {
	r := struct {
		ExceptionDetails struct {
			LineNumber, ColumnNumber int
			Url                      string
			Exception                struct {
				Description string
				Value       any
			}
		}
	}{}
	if err := json.Unmarshal(m, &r); err != nil {
		return fmt.Sprintf("unmarshal exception: %v: %s", err, m)
	}
	d := r.ExceptionDetails
	msg := cmp.Or(d.Exception.Description, fmt.Sprintf("%v", d.Exception.Value))
	return fmt.Sprintf("%s\n    at %s:%d:%d", msg, d.Url, d.LineNumber+1, d.ColumnNumber+1)
}
