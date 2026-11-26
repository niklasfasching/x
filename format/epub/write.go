package epub

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"regexp"
	"strings"

	"github.com/niklasfasching/x/soup"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"golang.org/x/net/html"
)

type Meta struct {
	ID, URL, Title, Creator, Subject, Series string
	SeriesIndex                              int
}

type xhtml struct {
	body   bytes.Buffer
	images []string
}

var (
	dropped = map[string]bool{
		"script": true, "style": true, "iframe": true, "svg": true, "video": true, "audio": true,
		"object": true, "embed": true, "noscript": true, "template": true, "source": true,
		"link": true, "meta": true, "base": true,
	}
	void    = map[string]bool{"area": true, "br": true, "col": true, "hr": true, "input": true, "wbr": true}
	xmlName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	screen  = image.Pt(800, 800)
)

func Write(m Meta, htmlDoc string) ([]byte, error) {
	doc, err := soup.Parse(strings.NewReader(htmlDoc))
	if err != nil {
		return nil, err
	}
	for _, a := range doc.All("a[href]") {
		if href := a.Attribute("href"); m.URL != "" && strings.HasPrefix(href, m.URL+"#") {
			a.SetAttribute("href", strings.TrimPrefix(href, m.URL))
		}
	}
	e, title, items, meta := &xhtml{}, xmlEscape(cmp.Or(strings.TrimSpace(m.Title), "Untitled")), "", ""
	for c := range doc.First("body").ChildNodes() {
		e.write(c)
	}
	for i := range e.images {
		items += fmt.Sprintf("<item id=\"img%d\" href=\"images/%d.jpg\" media-type=\"image/jpeg\"/>\n", i+1, i+1)
	}
	if m.Creator != "" {
		meta += "<dc:creator>" + xmlEscape(m.Creator) + "</dc:creator>\n"
	}
	if m.Subject != "" {
		meta += "<dc:subject>" + xmlEscape(m.Subject) + "</dc:subject>\n"
	}
	meta += "<dc:language>und</dc:language>\n"
	if m.Series != "" {
		meta += fmt.Sprintf("<meta name=\"calibre:series\" content=\"%s\"/>\n", xmlEscape(m.Series))
		meta += fmt.Sprintf("<meta name=\"calibre:series_index\" content=\"%d\"/>\n", m.SeriesIndex)
	}
	out := bytes.Buffer{}
	zw := zip.NewWriter(&out)
	add := func(name, data string) error {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		if name == "mimetype" {
			h.Method = zip.Store
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, data)
		return err
	}
	if err := errors.Join(
		add("mimetype", "application/epub+zip"),
		add("META-INF/container.xml", `<?xml version="1.0" encoding="utf-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
<rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>
`),
		add("OEBPS/nav.xhtml", `<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops">
<head><title>`+title+`</title></head>
<body><nav epub:type="toc"><ol><li><a href="text.xhtml">`+title+`</a></li></ol></nav></body>
</html>
`),
		add("OEBPS/text.xhtml", `<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" lang="und" xml:lang="und">
<head><title>`+title+`</title><link rel="stylesheet" href="style.css"/></head>
<body><article>`+e.body.String()+`</article></body>
</html>
`),
		add("OEBPS/style.css", `blockquote {
	margin-left: 1.5em;
	margin-right: 1.5em;
	font-style: italic;
}
figcaption {
	font-size: smaller;
	font-style: italic;
	text-align: center;
}
dd {
	margin-left: 1.5em;
}
small {
	font-size: smaller;
}
`),
		add("OEBPS/content.opf", fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="id">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:identifier id="id">%s</dc:identifier>
<dc:title>%s</dc:title>
%s<meta property="dcterms:modified">2000-01-01T00:00:00Z</meta>
</metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="text" href="text.xhtml" media-type="application/xhtml+xml"/>
<item id="css" href="style.css" media-type="text/css"/>
%s</manifest>
<spine><itemref idref="text"/></spine>
</package>
`, xmlEscape(m.ID), title, meta, items)),
	); err != nil {
		return nil, err
	}
	for i, img := range e.images {
		if err := add(fmt.Sprintf("OEBPS/images/%d.jpg", i+1), img); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (e *xhtml) write(n *soup.Node) {
	switch {
	case n.Type == html.TextNode:
		e.body.WriteString(xmlEscape(n.Data))
	case n.Type != html.ElementNode || dropped[n.Data]:
	case n.Data == "img":
		if src, ok := e.image(n.Attribute("src")); ok {
			fmt.Fprintf(&e.body, `<img src="%s" alt="%s"/>`, src, xmlEscape(n.Attribute("alt")))
		}
	case !xmlName.MatchString(n.Data):
		for c := range n.ChildNodes() {
			e.write(c)
		}
	default:
		e.body.WriteString("<" + n.Data)
		for _, a := range n.Attr {
			if a.Namespace == "" && a.Key != "xmlns" && xmlName.MatchString(a.Key) {
				fmt.Fprintf(&e.body, ` %s="%s"`, a.Key, xmlEscape(a.Val))
			}
		}
		if n.FirstChild == nil && void[n.Data] {
			e.body.WriteString("/>")
			return
		}
		e.body.WriteString(">")
		for c := range n.ChildNodes() {
			e.write(c)
		}
		e.body.WriteString("</" + n.Data + ">")
	}
}

func (e *xhtml) image(src string) (string, bool) {
	meta, data, ok := strings.Cut(src, ",")
	if !ok || !strings.HasPrefix(meta, "data:") || !strings.HasSuffix(meta, ";base64") {
		return "", false
	}
	bs, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return "", false
	}
	img, _, err := image.Decode(bytes.NewReader(bs))
	if err != nil {
		return "", false
	}
	r := img.Bounds()
	scale := min(1, float64(screen.X)/float64(r.Dx()), float64(screen.Y)/float64(r.Dy()))
	gray := image.NewGray(image.Rect(0, 0,
		max(1, int(float64(r.Dx())*scale)), max(1, int(float64(r.Dy())*scale))))
	draw.Draw(gray, gray.Bounds(), image.White, image.Point{}, draw.Src)
	xdraw.CatmullRom.Scale(gray, gray.Bounds(), img, r, draw.Over, nil)
	out := bytes.Buffer{}
	if err := jpeg.Encode(&out, gray, &jpeg.Options{Quality: 80}); err != nil {
		return "", false
	}
	e.images = append(e.images, out.String())
	return fmt.Sprintf("images/%d.jpg", len(e.images)), true
}

func xmlEscape(s string) string {
	b := strings.Builder{}
	xml.Escape(&b, []byte(s))
	return b.String()
}
