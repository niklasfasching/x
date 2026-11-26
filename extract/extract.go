package extract

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/niklasfasching/x/headless"
	"github.com/niklasfasching/x/sq"
	"github.com/niklasfasching/x/web"
	"golang.org/x/sync/singleflight"
)

var captureRewrites = []struct {
	*regexp.Regexp
	to string
}{
	{regexp.MustCompile(`^https://docs\.google\.com/document/d/([\w-]+).*$`),
		"https://docs.google.com/document/d/$1/mobilebasic"},
	{regexp.MustCompile(`^https://([\w-]+)\.dreamwidth\.org/(\d+\.html).*$`),
		"https://www.dreamwidth.org/users/$1/$2"},
}

func captureURL(url string) string {
	for _, r := range captureRewrites {
		if r.MatchString(url) {
			return r.ReplaceAllString(url, r.to)
		}
	}
	return url
}

type Extractor struct {
	*sq.KV[string, string]
	H     *headless.H
	queue chan struct{}
	sf    singleflight.Group
	debug bool
}

func New(kv *sq.KV[string, string], h *headless.H, debug bool) *Extractor {
	return &Extractor{KV: kv, H: h, queue: make(chan struct{}, 3), debug: debug}
}

func (e *Extractor) Fetch(ctx context.Context, url string, skipCache, store bool) (string, error) {
	if mhtml, err := e.Get("upload:" + url); err == nil {
		return mhtml, nil
	} else if mhtml, err := e.Get(url); err == nil && !skipCache {
		return mhtml, nil
	}
	log.Println("CAPTURING", url)
	r, mhtml, err := e.H.Capture(ctx, captureURL(url))
	if err != nil {
		return "", fmt.Errorf("capture: %w", err)
	} else if r.Status >= 400 {
		return "", fmt.Errorf("capture: %s: status %d", r.Url, r.Status)
	}
	if !store {
		return mhtml, nil
	} else if err := e.Set(url, mhtml); err != nil {
		return "", fmt.Errorf("capture set: %w", err)
	}
	return mhtml, nil
}

func (e *Extractor) Extract(ctx context.Context, dir, url string, skipCache, store bool) (map[string]any, error) {
	v, err, _ := e.sf.Do(fmt.Sprint(url, skipCache, store), func() (any, error) {
		return e.extract(ctx, dir, url, skipCache, store)
	})
	m, _ := v.(map[string]any)
	return m, err
}

func (e *Extractor) extract(ctx context.Context, dir, url string, skipCache, store bool) (map[string]any, error) {
	select {
	case e.queue <- struct{}{}:
		defer func() { <-e.queue }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	mhtml, err := e.Fetch(ctx, url, skipCache, store)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	h.Write([]byte(url))
	id := fmt.Sprintf("%x", h.Sum(nil))
	if err := os.MkdirAll(dir, os.ModePerm); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(dir, id+".mhtml"))
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(mhtml), 0644); err != nil {
		return nil, err
	}
	defer func() { os.Remove(path) }()
	s, err := e.H.Open("about:blank", nil)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	loadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = s.Await(loadCtx, "Page.loadEventFired", func() error { return s.Visit("file://" + path) })
	cancel()
	if err != nil {
		return nil, err
	}
	s.BindUA("console.log", func(args ...any) { log.Println("console", args) })
	go func() {
		for err := range s.Err {
			log.Println(err)
		}
	}()
	script, err := e.script()
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	err = s.EvalUA(script, &m)
	if !e.debug {
		m["url"] = url
		return m, err
	} else {
		s.Handle("Runtime.consoleAPICalled", func(v struct {
			Type string
			Args []struct {
				Value       any
				Description string
				Preview     json.RawMessage
			}
		}) {
			args := []any{}
			for _, arg := range v.Args {
				if arg.Preview != nil {
					args = append(args, string(arg.Preview))
				} else if arg.Value != nil {
					args = append(args, arg.Value)
				} else {
					args = append(args, arg.Description)
				}
			}
			log.Println(append([]any{v.Type}, args...)...) // TODO
		})
		s.Handle("Page.loadEventFired", func(v any) {
			script, err := e.script()
			if err != nil {
				log.Println("script", err)
			}
			if err = s.EvalTempUA(script, nil); err != nil {
				log.Println("eval", err)
			}
		})
		select {}
	}
}

func (e *Extractor) script() (string, error) {
	scriptBS, err := fs.ReadFile(web.Assets(e.debug), "extract.mjs")
	if err != nil {
		return "", err
	}
	re := regexp.MustCompile(`(?m)^export\s`)
	script := re.ReplaceAllString(string(scriptBS), "")
	return fmt.Sprintf("%s\n await extract(document, %v)", script, e.debug), nil
}
