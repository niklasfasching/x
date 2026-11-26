package epub

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestWrite(t *testing.T) {
	dataURI := func(mime string, encode func(*bytes.Buffer, image.Image) error, w, h int) string {
		img, out := image.NewNRGBA(image.Rect(0, 0, w, h)), &bytes.Buffer{}
		img.Set(0, 0, color.NRGBA{255, 0, 0, 255})
		if err := encode(out, img); err != nil {
			t.Fatal(err)
		}
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(out.Bytes())
	}
	pngURI := dataURI("image/png", func(b *bytes.Buffer, i image.Image) error { return png.Encode(b, i) }, 1000, 100)
	gifURI := dataURI("image/gif", func(b *bytes.Buffer, i image.Image) error { return gif.Encode(b, i, nil) }, 10, 1600)
	webpURI := "data:image/webp;base64,UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="
	for _, tc := range []struct {
		name, html string
		want       []string
		sizes      []image.Point
	}{
		{"xhtml", `<p class="a" data-x='1"2' @click="x" xml:lang="de">a &amp; b&nbsp;c<br>d</p><hr><o:p>kept</o:p>`,
			[]string{`<article><p class="a" data-x="1&#34;2">a &amp; b` + "\u00a0" + `c<br/>d</p><hr/>kept</article>`}, nil},
		{"dropped", `<p>x<!-- c --></p><script>s()</script><style>p{}</style><iframe src="y"></iframe><svg><text>t</text></svg><video><source src="v"></video>`,
			[]string{`<article><p>x</p></article>`}, nil},
		{"control chars", "<p>a\x01b\tc</p>", []string{"<p>a\uFFFDb&#x9;c</p>"}, nil},
		{"links", `<h2 id="heading-1">Heading</h2>
			<a href="https://example.test/a?b=1&amp;c=2#heading-1">absolute</a>
			<a href="https://example.test/other#heading-1">other article</a>`,
			[]string{`<a href="#heading-1">absolute</a>`,
				`<a href="https://example.test/other#heading-1">other article</a>`}, nil},
		{"images", `<img src="` + pngURI + `" alt="a&quot;" width="9"><img src="` + gifURI + `"><img src="` + webpURI + `">` +
			`<img src="data:image/svg+xml;charset=utf-8,%3Csvg%3E"><img src="https://example.test/i.png"><img src="data:image/png;base64,bm9wZQ==">`,
			[]string{`<img src="images/1.jpg" alt="a&#34;"/><img src="images/2.jpg" alt=""/><img src="images/3.jpg" alt=""/></article>`},
			[]image.Point{{800, 80}, {5, 800}, {1, 1}}},
	} {
		m := Meta{ID: "test:7", URL: "https://example.test/a?b=1&c=2", Title: `T & "q" <x>`,
			Creator: "1.3h · example.test", Subject: "\U000323AF 0075", Series: "\U000323AF series",
			SeriesIndex: -7}
		b, err := Write(m, tc.html)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		} else if f := z.File[0]; f.Name != "mimetype" || f.Method != zip.Store {
			t.Errorf("%s: first entry %q method %d", tc.name, f.Name, f.Method)
		}
		text, opf, sizes := "", "", []image.Point{}
		for _, f := range z.File {
			r, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			bs, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			if f.Name == "OEBPS/text.xhtml" {
				text = string(bs)
			} else if f.Name == "OEBPS/content.opf" {
				opf = string(bs)
			} else if strings.HasSuffix(f.Name, ".jpg") {
				img, err := jpeg.Decode(bytes.NewReader(bs))
				if err != nil {
					t.Fatalf("%s: %s: %v", tc.name, f.Name, err)
				} else if _, ok := img.(*image.Gray); !ok {
					t.Errorf("%s: %s is %T, not gray", tc.name, f.Name, img)
				}
				sizes = append(sizes, img.Bounds().Size())
			}
		}
		if err := strictXML([]byte(text)); err != nil {
			t.Errorf("%s: text.xhtml is not well-formed: %v\n%s", tc.name, err, text)
		}
		for _, want := range []string{
			`<dc:creator>1.3h · example.test</dc:creator>`,
			`<meta name="calibre:series_index" content="-7"/>`,
			"<dc:subject>\U000323AF 0075</dc:subject>",
		} {
			if !strings.Contains(opf, want) {
				t.Errorf("%s: content.opf does not contain %q:\n%s", tc.name, want, opf)
			}
		}
		for _, want := range tc.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: text.xhtml does not contain %q:\n%s", tc.name, want, text)
			}
		}
		if !reflect.DeepEqual(sizes, tc.sizes) && len(sizes)+len(tc.sizes) > 0 {
			t.Errorf("%s: image sizes %v, want %v", tc.name, sizes, tc.sizes)
		}
		if r, err := New(b); err != nil || r.Title != m.Title {
			t.Errorf("%s: read back title %q, %v", tc.name, r.Title, err)
		}
	}
}

func strictXML(b []byte) error {
	d := xml.NewDecoder(bytes.NewReader(b))
	for {
		if _, err := d.Token(); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}
