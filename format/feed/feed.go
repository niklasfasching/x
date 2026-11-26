package feed

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Feed struct {
	Title   string
	Entries []Entry
}

type Entry struct {
	URL, Title, Summary string
	Date                time.Time
}

func Parse(bs []byte, base *url.URL, limit int) (*Feed, error) {
	// https://cyber.harvard.edu/rss/rss.html
	type item struct {
		Title       string `xml:"title"`
		Description string `xml:"description"`
		Summary     string `xml:"summary"`
		Link        struct {
			Text string `xml:",chardata"`
			Href string `xml:"href,attr"`
		} `xml:"link"`
		PubDate   string `xml:"pubDate"`
		Published string `xml:"published"`
	}
	xf := struct {
		Title   string `xml:"channel>title"`
		Items   []item `xml:"channel>item"`
		Entries []item `xml:"entry"`
	}{}
	if err := xml.Unmarshal(bs, &xf); err != nil {
		return nil, err
	}
	f := &Feed{Title: xf.Title}
	for _, e := range append(xf.Items, xf.Entries...) {
		link := cmp.Or(e.Link.Text, e.Link.Href)
		if e.Title == "" || link == "" {
			continue
		}
		u, err := base.Parse(strings.TrimSpace(link))
		if err != nil {
			continue
		}
		t := time.Time{}
		if e.PubDate != "" {
			t, err = time.Parse(time.RFC1123, e.PubDate)
			if err != nil {
				t, _ = time.Parse(time.RFC1123Z, e.PubDate)
			}
		} else {
			t, _ = time.Parse(time.RFC3339, e.Published)
		}
		f.Entries = append(f.Entries, Entry{
			URL:     u.String(),
			Title:   e.Title,
			Summary: cmp.Or(e.Summary, e.Description),
			Date:    t,
		})
		if len(f.Entries) == limit {
			break
		}
	}
	if f.Title == "" && len(f.Entries) == 0 {
		return nil, errors.New("no feed content")
	}
	return f, nil
}

func Discover(ctx context.Context, c *http.Client, origin string) (string, error) {
	// https://jamesg.blog/2025/03/08/common-paths-for-web-feeds
	for _, path := range []string{"/feed", "/feed.xml", "/rss", "/rss.xml"} {
		req, err := http.NewRequestWithContext(ctx, "HEAD", origin+path, nil)
		if err != nil {
			continue
		}
		res, err := c.Do(req)
		if err != nil {
			continue
		}
		res.Body.Close()
		if res.StatusCode == 200 {
			return path, nil
		}
	}
	return "", fmt.Errorf("no feed found")
}
