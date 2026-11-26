package git

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type Ignore []*IgnorePattern
type IgnorePattern struct {
	Re      *regexp.Regexp
	Negated bool
}

var ignorePatternRep = strings.NewReplacer(
	".", "[.]", "*", "[^/]*",
	"///", "/", "//", "/",
)

func NewIgnore(dir, content string) (g Ignore, err error) {
	for _, l := range strings.Split(content, "\n") {
		l, isNegated := strings.TrimSpace(l), false
		if strings.Contains(l, `\`) || strings.Contains(l, "**") {
			return nil, fmt.Errorf("only simple patterns are supported: %q", l)
		} else if l == "" || strings.HasPrefix(l, `#`) {
			continue
		}
		if l[0] == '!' {
			isNegated, l = true, l[1:]
		}
		if l[0] == '/' {
			l = "/" + dir + "/" + l
		}
		if !strings.HasSuffix(l, "/") {
			l += "($|/)"
		}
		r, err := regexp.Compile("(^|/)" + ignorePatternRep.Replace(l))
		if err != nil {
			return nil, err
		}
		g = append(g, &IgnorePattern{r, isNegated})
	}
	return g, nil
}

func (g *Ignore) IsIgnored(path string) bool {
	path, ignore := strings.ReplaceAll(path, string(os.PathSeparator), "/"), false
	if filepath.Base(path) == ".git" {
		return true
	} else if g == nil {
		return false
	}
	for _, p := range *g {
		if p.Re.MatchString(path) {
			ignore = !p.Negated
		}
	}
	return ignore
}

func (g Ignore) Walk(dir string, f func(string, os.DirEntry) error) error {
	fis, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, fi := range fis {
		if fi.Name() == ".gitignore" {
			bs, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
			if err != nil {
				return err
			}
			_g, err := NewIgnore(dir, string(bs))
			if err != nil {
				return err
			}
			g = append(g, _g...)
			break
		}
	}
	for _, fi := range fis {
		path := filepath.Join(dir, fi.Name())
		if g.IsIgnored(path) {
			continue
		} else if fi.IsDir() {
			g.Walk(path, f)
		} else {
			f(path, fi)
		}
	}
	return nil
}
