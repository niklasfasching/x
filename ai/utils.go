package ai

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"

	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"maps"

	"github.com/niklasfasching/x/format/delta"
	"github.com/niklasfasching/x/format/jml"
	"github.com/niklasfasching/x/soup"
	"github.com/niklasfasching/x/util"
	"github.com/niklasfasching/x/web"
	"github.com/niklasfasching/x/web/htmpl"
	"golang.org/x/sync/errgroup"
)

type MockHandler func(context.Context, *Chat) ([]Block, error)
type MockAPI []MockHandler

type RawJSON []byte

//go:embed templates/*.gohtml
var TemplateFS embed.FS
var Template = NewTemplate()
var ErrContextOverflow = errors.New("context window exceeded")
var MaxToolResultBytes = 64 * 1024

var TemplateFuncs = template.FuncMap{"md": MD, "mtime": func(t time.Time) string {
	if t.IsZero() {
		return ""
	} else if y, m, d := time.Now().Date(); y == t.Year() && m == t.Month() && d == t.Day() {
		return t.Format("15:04")
	}
	return t.Format("02.01 15:04")
}, "dict": func(kvs ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i < len(kvs); i += 2 {
		m[kvs[i].(string)] = kvs[i+1]
	}
	return m
}, "models": func() []Client {
	clients := slices.Collect(maps.Values(Models))
	slices.SortFunc(clients, func(a, b Client) int {
		return strings.Compare(a.Name(), b.Name())
	})
	return clients
}, "chatHref": func(_ any, id string) string {
	return "/chat/" + id
}}

func NewTemplate() *htmpl.Template {
	t := template.New("").Funcs(web.Funcs).Funcs(TemplateFuncs)
	t = template.Must(t.ParseFS(web.TemplateFS, "templates/_css/*"))
	t = template.Must(t.ParseFS(TemplateFS, "templates/*.gohtml"))
	return htmpl.NewCompiler(htmpl.ProcessDirectives).MustCompile(t)
}

func (a MockAPI) Send(ctx context.Context, ch *Chat) ([]Block, Usage, error) {
	for _, f := range a {
		if blks, err := f(ctx, ch); err != nil {
			return nil, Usage{}, err
		} else if blks != nil {
			return blks, Usage{}, nil
		}
	}
	return nil, Usage{}, fmt.Errorf("mock: no route for %+v", ch.Messages[len(ch.Messages)-1])
}

func (a MockAPI) Name() string  { return "mock" }
func (a MockAPI) Label() string { return "mock" }

func (r RawJSON) String() string {
	v := new(any)
	if err := json.Unmarshal(r, v); err != nil {
		return string(r)
	} else if bs, err := json.MarshalIndent(v, "", "  "); err != nil {
		return string(r)
	} else {
		return string(bs)
	}
}

func (r RawJSON) MarshalJSON() ([]byte, error) {
	if len(r) == 0 {
		return []byte("null"), nil
	} else if err := json.Unmarshal(r, &struct{}{}); err == nil {
		return r, nil
	}
	return json.Marshal(string(r))
}

func (r *RawJSON) UnmarshalJSON(bs []byte) error {
	*r = append((*r)[0:0], bs...)
	return nil
}

func Func[T any](name, description string, fn func(context.Context, T) Block) Tool {
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct {
		panic("ai: Func args must be a struct")
	}
	return Tool{name, description, MapStructArgs(t),
		func(ctx context.Context, b1 Block) Block {
			b2, v, start := Block{}, new(T), time.Now()
			d := json.NewDecoder(bytes.NewReader(b1.Input))
			d.DisallowUnknownFields()
			if err := d.Decode(v); err != nil {
				b2 = Error(err, "error: "+name, fmt.Sprintf("%d bytes", len(b1.Input)))
			} else {
				b2 = fn(ctx, *v)
			}
			if d := time.Since(start); d > 10*time.Second {
				b2.Summary += fmt.Sprintf("(%.0fs)", d.Seconds())
			}
			b2.Type, b2.ToolUseID = "tool_result", b1.ID
			if n := len(b2.Content); n > MaxToolResultBytes {
				b2.Content = b2.Content[:MaxToolResultBytes] +
					fmt.Sprintf("\n...[truncated: %d bytes]", n-MaxToolResultBytes)
			}
			b2.Content = utf8(b2.Content)
			b2.Summary, b2.Details = utf8(b2.Summary), utf8(b2.Details)
			return b2
		}}
}

// Text is a convenience constructor for the common tool-result case where the
// model sees `content` and the user sees a one-line `summary`.
func Text(content, summary string, details ...string) Block {
	return Block{Content: content, Summary: summary, Details: strings.Join(details, "\n")}
}

func Error(err error, summary string, details ...string) Block {
	text := strings.Join(append([]string{err.Error()}, details...), "\n")
	return Block{Content: text, Summary: summary, Details: text, IsError: true}
}

func JMLBlock(summary string, err error, v any) Block {
	bs, _ := jml.Marshal(v)
	out := string(bs)
	if err != nil {
		return Error(err, summary, out)
	}
	return Text(out, summary, out)
}

func MapStructArgs(t reflect.Type) json.RawMessage {
	bs, _ := json.Marshal(schemaFor(t))
	return bs
}

func schemaFor(t reflect.Type) map[string]any {
	ts := map[reflect.Kind]string{
		reflect.Bool: "boolean", reflect.String: "string",
		reflect.Int: "integer", reflect.Float64: "number",
	}
	if v, ok := ts[t.Kind()]; ok {
		return map[string]any{"type": v}
	}
	switch t.Kind() {
	case reflect.Interface:
		return map[string]any{}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": schemaFor(t.Elem())}
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			panic("ai: Func args map keys must be string")
		}
		return map[string]any{"type": "object", "additionalProperties": schemaFor(t.Elem())}
	case reflect.Struct:
		ps, rs := map[string]any{}, []string{}
		for i := range t.NumField() {
			f, p := t.Field(i), schemaFor(t.Field(i).Type)
			p["description"] = f.Tag.Get("doc")
			name := strings.ToLower(f.Name[:1]) + f.Name[1:]
			ps[name] = p
			if f.Tag.Get("optional") != "true" {
				rs = append(rs, name)
			}
		}
		return map[string]any{"type": "object", "properties": ps, "required": rs}
	default:
		panic("ai: unsupported Func args field type")
	}
}

func MapStringArgs(ks ...string) json.RawMessage {
	m := map[string]any{}
	for _, n := range ks {
		m[n] = map[string]string{"type": "string"}
	}
	bs, _ := json.Marshal(map[string]any{"type": "object", "properties": m, "required": ks})
	return bs
}

func Msg(role, text string, imgs ...ImageSource) Message {
	blks := []Block{}
	if text != "" {
		blks = append(blks, Block{Type: "text", Text: utf8(text)})
	}
	for i, img := range imgs {
		blks = append(blks, Block{
			Type:    "image",
			Source:  &ImageSource{Type: "base64", MediaType: img.MediaType, Data: img.Data},
			Src:     template.URL("data:" + img.MediaType + ";base64," + img.Data),
			Caption: fmt.Sprintf("image %d: %s", i+1, img.MediaType),
		})
	}
	return Message{Role: role, Content: blks}
}

func Use(name, input string) Block {
	return Block{Type: "tool_use", ID: name, Name: name, Input: RawJSON(input)}
}

func EditTool(vfs WriteFS) Tool {
	return Func("edit", "Create or update a file. Leave Find empty to write Replace as the full file contents (also creates the file if missing). Otherwise Find must match a single existing substring; it is replaced with Replace.",
		func(_ context.Context, req struct {
			Path    string `doc:"File path"`
			Find    string `doc:"Old text to replace; empty means write Replace as the full file" optional:"true"`
			Replace string `doc:"New text, or full file contents when Find is empty"`
		}) Block {
			p := relPath(req.Path)
			bs, err := fs.ReadFile(vfs, p)
			if errors.Is(err, fs.ErrNotExist) && req.Find == "" {
				diff, _ := delta.Ops{{Type: "+", Vs: strings.Split(req.Replace, "\n")}}.Render(false, nil)
				if err := vfs.Write(p, []byte(req.Replace)); err != nil {
					return Error(err, fmt.Sprintf("Create: %q failed", p))
				}
				return Text("ok", fmt.Sprintf("Create: %q", p), diff)
			} else if err != nil {
				return Error(err, "read failed")
			}
			s, res := string(bs), req.Replace
			if req.Find != "" && !strings.Contains(s, req.Find) {
				return Error(fmt.Errorf("edit %q: text not found", p), "edit: error")
			} else if req.Find != "" {
				res = strings.Replace(s, req.Find, req.Replace, 1)
			}
			diff, _ := delta.Diff(s, res, "\n").Render(false, func(op delta.Op) bool {
				return op.Type != "="
			})
			if err := vfs.Write(p, []byte(res)); err != nil {
				return Error(err, "edit: write failed")
			}
			return Text("edit: ok", p, diff)
		})
}

func DeleteTool(vfs WriteFS) Tool {
	return Func("delete", "Delete a file or directory recursively.",
		func(_ context.Context, req struct {
			Path string `doc:"File or directory path to delete"`
		}) Block {
			p := relPath(req.Path)
			if err := vfs.Delete(p); err != nil {
				return Error(err, "delete failed")
			}
			return Text("ok", fmt.Sprintf("Deleted: %q", p))
		})
}

func CopyTool(vfs WriteFS) Tool {
	return Func("copy", "Copy a file from one path to another.",
		func(_ context.Context, req struct {
			Path string `doc:"Source path"`
			To   string `doc:"Destination path"`
		}) Block {
			src, dst := relPath(req.Path), relPath(req.To)
			f, err := vfs.Open(src)
			if err != nil {
				return Error(err, "read failed")
			}
			defer f.Close()
			if bs, err := io.ReadAll(f); err != nil {
				return Error(err, "read failed")
			} else if err := vfs.Write(dst, bs); err != nil {
				return Error(err, "write failed")
			}
			return Text("ok", fmt.Sprintf("Copied: %q to %q", src, dst))
		})
}

func MoveTool(vfs WriteFS) Tool {
	return Func("move", "Move (rename) a file or directory.",
		func(_ context.Context, req struct {
			Path string `doc:"Current path"`
			To   string `doc:"New path"`
		}) Block {
			src, dst := relPath(req.Path), relPath(req.To)
			if err := vfs.Move(src, dst); err != nil {
				return Error(err, "move failed")
			}
			return Text("ok", fmt.Sprintf("Moved: %q to %q", src, dst))
		})
}

func SaveImageTool(vfs WriteFS) Tool {
	return Func("save_image",
		"Save an image from the most recent user message that contained image uploads. "+
			"N is 1-indexed in the order the images appeared in that message.",
		func(ctx context.Context, req struct {
			N    int    `doc:"Image number (1-indexed) within the most recent user message containing images"`
			Path string `doc:"Destination path"`
		}) Block {
			ch := ctx.Value("ai/chat").(*Chat)
			src, err := findUserImage(ch, req.N)
			if err != nil {
				return Error(err, "image not found")
			}
			data, err := base64.StdEncoding.DecodeString(src.Data)
			if err != nil {
				return Error(err, "decode failed")
			}
			p := relPath(req.Path)
			if err := vfs.Write(p, data); err != nil {
				return Error(err, "save failed")
			}
			return Text("ok", fmt.Sprintf("Saved image %d (%s) to %q", req.N, src.MediaType, p))
		})
}

func findUserImage(ch *Chat, n int) (*ImageSource, error) {
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		m := ch.Messages[i]
		if m.Role != "user" {
			continue
		}
		imgs := []*ImageSource{}
		for _, b := range m.Content {
			if b.Type == "image" && b.Source != nil {
				imgs = append(imgs, b.Source)
			}
		}
		if len(imgs) == 0 {
			continue
		}
		if n < 1 || n > len(imgs) {
			return nil, fmt.Errorf("image %d not found (have %d)", n, len(imgs))
		}
		return imgs[n-1], nil
	}
	return nil, fmt.Errorf("no images found in chat")
}

func GlobTool(vfs fs.FS) Tool {
	return Func("glob",
		"Glob returns the names (one per line) of all files matching the pattern.",
		func(ctx context.Context, req struct {
			Pattern string `doc:"golang path.Match glob pattern"`
		}) Block {
			p := "/" + relPath(req.Pattern)
			vs, err := util.Glob(vfs, "/", p)
			if err != nil {
				return Error(err, "glob failed")
			}
			out := strings.Join(vs, "\n")
			return Text(out, fmt.Sprintf("glob: %q: %d matches", p, len(vs)), out)
		})
}

func ReadTool(vfs fs.FS) Tool {
	return Func("read",
		"Read the contents of a file. Use Offset and Limit for large files.",
		func(ctx context.Context, req struct {
			Path   string `doc:"Absolute path to the file to read"`
			Offset int    `doc:"Line number to start reading from (1-indexed)" optional:"true"`
			Limit  int    `doc:"Maximum number of lines to read (default: 1000; -1 for full file)" optional:"true"`
		}) Block {
			p := relPath(req.Path)
			f, err := vfs.Open(p)
			if err != nil {
				return Error(err, "read failed")
			}
			defer f.Close()
			limit, offset := req.Limit, max(req.Offset, 1)
			if limit == 0 {
				limit = 1000
			}
			w, s, n, i := &strings.Builder{}, bufio.NewScanner(f), 0, 0
			for s.Scan() {
				if i++; i < offset {
					continue
				} else if limit != -1 && n >= limit {
					break
				} else if n > 0 {
					w.WriteByte('\n')
				}
				w.WriteString(s.Text())
				n++
			}
			if err := s.Err(); err != nil {
				return Error(err, "read failed", w.String())
			}
			return Text(w.String(), fmt.Sprintf("Read %d lines of %s", n, p))
		})
}

func GrepTool(vfs fs.FS) Tool {
	return Func("grep",
		"Search for a Go regexp pattern in files within a directory (recursive).",
		func(ctx context.Context, req struct {
			Pattern string `doc:"Regexp pattern to search for"`
			Path    string `doc:"Directory to search in (default: .)" optional:"true"`
			Limit   int    `doc:"Max returned lines (default: 100; -1 for all)" optional:"true"`
		}) Block {
			re, err := regexp.Compile(req.Pattern)
			if err != nil {
				return Error(err, fmt.Sprintf("bad pattern: %q", req.Pattern))
			}
			w, n, p := &strings.Builder{}, 0, relPath(req.Path)
			err = fs.WalkDir(vfs, p, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				bs, err := fs.ReadFile(vfs, path)
				if err != nil {
					return nil
				}
				if bytes.Contains(bs[:min(len(bs), 512)], []byte{0}) {
					return nil
				}
				for i, line := range strings.Split(string(bs), "\n") {
					if re.MatchString(line) {
						fmt.Fprintf(w, "%s:%d:%s\n", path, i+1, line)
						n++
					}
					if w.Len() > 1024*1024 {
						w.WriteString("\n...[truncated (output > 1mb)]")
						return filepath.SkipAll
					}
					if req.Limit != -1 && n >= cmp.Or(req.Limit, 100) {
						return filepath.SkipAll
					}
				}
				return nil
			})
			if err != nil {
				return Error(err, "grep failed")
			}
			out := w.String()
			return Text(out, fmt.Sprintf("grep: %d matches for %q", n, req.Pattern), out)
		})
}

func FetchTool(h http.Handler, vfs WriteFS, docs ...string) Tool {
	return Func("fetch",
		"Fetch a URL and return status, headers, and body. "+strings.Join(docs, "\n"),
		func(ctx context.Context, req struct {
			URL     string            `doc:"Absolute http(s) URL to fetch"`
			Method  string            `doc:"HTTP method (default: GET)" optional:"true"`
			Body    string            `doc:"Request Body (optional)" optional:"true"`
			Headers map[string]string `doc:"Request Headers (optional)" optional:"true"`
			Text    bool              `doc:"Return normalized text extracted from HTML" optional:"true"`
			Limit   int               `doc:"Max returned body bytes (default: 4096; -1 for all up to 1mb)" optional:"true"`
			Path    string            `doc:"Path to safe the body bytes to (default: stdout)" optional:"true"`
		}) Block {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			r, err := http.NewRequestWithContext(ctx, cmp.Or(req.Method, "GET"), req.URL,
				bytes.NewBufferString(req.Body))
			if err != nil {
				return Error(err, "request failed")
			}
			r.Header.Set("User-Agent", "Mozilla/5.0 Chrome/130")
			r.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
			r.Header.Set("Accept-Language", "en-US,en;q=0.9")
			for k, v := range req.Headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			resp := w.Result()
			defer resp.Body.Close()
			bs, err := io.ReadAll(resp.Body)
			if err != nil {
				return Error(err, "read failed")
			}
			body, path := string(bs), ""
			if req.Path != "" {
				if vfs == nil {
					return Error(fmt.Errorf("fetch: Path set but no filesystem available"), "save failed")
				}
				path = relPath(req.Path)
				if err := vfs.Write(path, bs); err != nil {
					return Error(err, "save failed")
				}
			}
			if req.Text {
				n, err := soup.Parse(strings.NewReader(body))
				if err != nil {
					return Error(err, "parse failed")
				}
				body = n.TrimmedText()
			}
			limit := cmp.Or(req.Limit, 4096)
			if limit != -1 && len(body) > limit {
				body = body[:limit] + "\n...[truncated]"
			}
			out, err := json.MarshalIndent(map[string]any{
				"url":     req.URL,
				"status":  resp.StatusCode,
				"headers": resp.Header,
				"body":    body,
			}, "", "  ")
			if err != nil {
				return Error(err, "marshal failed")
			}
			method := cmp.Or(req.Method, "GET")
			summary := fmt.Sprintf("%s %s: %d", method, req.URL, resp.StatusCode)
			details := fmt.Sprintf("%s %s\nstatus: %d\n", method, req.URL, resp.StatusCode)
			if req.Body != "" {
				details += fmt.Sprintf("body: %d bytes\n", len(req.Body))
			}
			if len(req.Headers) > 0 {
				details += "request headers:\n"
				for k, v := range req.Headers {
					details += fmt.Sprintf("  %s: %s\n", k, v)
				}
			}
			format := cmp.Or(resp.Header.Get("Content-Type"), "unknown")
			details += fmt.Sprintf("response: %d bytes (format: %s)\n", len(bs), format)
			if path != "" {
				details += fmt.Sprintf("saved to: %q\n", path)
			}
			details += "preview:\n" + body[:min(300, len(body))] + "...\n"
			return Text(string(out), summary, details)
		})
}

func SearchTool() Tool {
	return Func("web_search",
		"Search the web using multiple engines (DuckDuckGo, Marginalia, Wikipedia, Mojeek). "+
			"Use for recent information or facts not in the codebase.",
		func(ctx context.Context, req struct {
			Query string `doc:"Search query"`
		}) Block {
			q := url.QueryEscape(req.Query)
			engines := []struct{ Name, URL string }{
				{"DuckDuckGo", "https://html.duckduckgo.com/html/?q=" + q},
				{"Marginalia", "https://search.marginalia.nu/search?query=" + q},
				{"Wikipedia", "https://en.wikipedia.org/w/api.php?" +
					"action=query&list=search&srsearch=" + q + "&format=json&srlimit=10"},
				{"Mojeek", "https://www.mojeek.com/search?q=" + q},
			}
			results := make([]string, len(engines))
			g, ctx := errgroup.WithContext(ctx)
			for i, e := range engines {
				g.Go(func() error {
					req, err := http.NewRequestWithContext(ctx, "GET", e.URL, nil)
					if err != nil {
						results[i] = fmt.Sprintf("%s: %v", e.URL, err)
						return nil
					}
					req.Header.Set("User-Agent", "Mozilla/5.0 Chrome/130")
					req.Header.Set("Accept", "text/html,application/json,*/*")
					res, err := http.DefaultClient.Do(req)
					if err != nil {
						results[i] = fmt.Sprintf("%s: %v", e.URL, err)
						return nil
					}
					defer res.Body.Close()
					bs, err := io.ReadAll(res.Body)
					if err != nil {
						results[i] = fmt.Sprintf("%s: %v", e.URL, err)
						return nil
					}
					body := string(bs)
					if !strings.Contains(res.Header.Get("Content-Type"), "json") {
						if n, err := soup.Parse(strings.NewReader(body)); err == nil {
							body = n.TrimmedText()
						}
					}
					if len(body) > 4096 {
						body = body[:4096] + "...[truncated]"
					}
					results[i] = "=== " + e.Name + " ===\n" + body
					return nil
				})
			}
			if err := g.Wait(); err != nil {
				return Error(err, fmt.Sprintf("search for %q failed", req.Query))
			}
			out := strings.Join(results, "\n\n")
			return Text(out, fmt.Sprintf("searched web for %q", req.Query), out)
		},
	)
}

func Script(replies ...[]Block) MockHandler {
	i := 0
	return func(ctx context.Context, ch *Chat) ([]Block, error) {
		if i >= len(replies) {
			return nil, fmt.Errorf("mock: out of replies (call %d)", i)
		}
		bs := replies[i]
		i++
		return bs, nil
	}
}

func Replier(pattern string, f func(context.Context, []string) []Block) MockHandler {
	re := regexp.MustCompile(pattern)
	return func(ctx context.Context, ch *Chat) ([]Block, error) {
		for _, b := range ch.Messages[len(ch.Messages)-1].Content {
			s := b.Text
			if b.Type == "tool_result" {
				s = "<" + b.ToolUseID + ">" + b.Content
			}
			if m := re.FindStringSubmatch(s); m != nil {
				return f(ctx, m), nil
			}
		}
		return nil, nil
	}
}

func MD(s string) template.HTML {
	inline := func(l string) string {
		l = template.HTMLEscapeString(l)
		if a, b, ok := strings.Cut(l, "["); ok {
			if t, c, ok := strings.Cut(b, "]("); ok {
				if u, d, ok := strings.Cut(c, ")"); ok &&
					(strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") ||
						strings.HasPrefix(u, "/") || strings.HasPrefix(u, "#")) {
					if strings.HasSuffix(a, "!") {
						l = a[:len(a)-1] + fmt.Sprintf(`<img src=%q alt=%q>`, u, t) + d
					} else {
						l = a + `<a href="` + u + `">` + t + `</a>` + d
					}
				}
			}
		}
		pairs := [][2]string{{"`", "code"}, {"**", "b"}, {"~~", "s"}, {"*", "i"}, {"_", "i"}}
		for _, x := range pairs {
			for strings.Count(l, x[0]) > 1 {
				a, b, _ := strings.Cut(l, x[0])
				c, d, _ := strings.Cut(b, x[0])
				l = a + "<" + x[1] + ">" + c + "</" + x[1] + ">" + d
			}
		}
		return l
	}
	delim := func(l string) bool {
		if !strings.Contains(l, "|") {
			return false
		}
		for _, c := range strings.Split(strings.Trim(l, "|"), "|") {
			c = strings.TrimSpace(c)
			if c == "" || strings.Trim(c, ":-") != "" || !strings.Contains(c, "-") {
				return false
			}
		}
		return true
	}
	cells := func(l, tag string) string {
		row := ""
		for _, c := range strings.Split(strings.Trim(l, "|"), "|") {
			row += "<" + tag + ">" + inline(strings.TrimSpace(c)) + "</" + tag + ">"
		}
		return "<tr>" + row + "</tr>"
	}
	res, tbl, pre := []string{}, false, false
	lines := strings.Split(s, "\n")
	for i, l := 0, ""; i < len(lines); i++ {
		l = lines[i]
		if strings.HasPrefix(l, "```") {
			pre = !pre
			if pre {
				res = append(res, "<pre><code>")
			} else {
				res = append(res, "</code></pre>")
			}
			continue
		}
		if pre {
			res = append(res, template.HTMLEscapeString(l))
			continue
		}
		if tbl && !strings.Contains(l, "|") {
			tbl = false
			res = append(res, "</tbody></table>")
		}
		if tbl {
			res = append(res, cells(l, "td"))
			continue
		}
		if strings.Contains(l, "|") && i+1 < len(lines) && delim(lines[i+1]) {
			tbl = true
			res = append(res, "<table><thead>"+cells(l, "th")+"</thead><tbody>")
			i++
			continue
		}
		switch {
		case strings.HasPrefix(l, "### "):
			res = append(res, "<h3>"+inline(l[4:])+"</h3>")
		case strings.HasPrefix(l, "## "):
			res = append(res, "<h2>"+inline(l[3:])+"</h2>")
		case strings.HasPrefix(l, "# "):
			res = append(res, "<h1>"+inline(l[2:])+"</h1>")
		case l == "---" || l == "***":
			res = append(res, "<hr>")
		case strings.HasPrefix(l, "> "):
			res = append(res, "<blockquote>"+inline(l[2:])+"</blockquote>")
		default:
			res = append(res, inline(l))
		}
	}
	if tbl {
		res = append(res, "</tbody></table>")
	}
	return template.HTML(strings.Join(res, "\n"))
}

func utf8(s string) string {
	return strings.ToValidUTF8(s, "")
}

func isContextOverflow(status int, body string) bool {
	body = strings.ToLower(body)
	return status == 400 &&
		regexp.MustCompile(`context window|max_tokens`).MatchString(body) &&
		regexp.MustCompile(`limit|length|exceeds`).MatchString(body)
}
