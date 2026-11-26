package util

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
)

// good enough; https://github.com/golang/go/issues/11862
func Glob(vfs fs.FS, root, pattern string) (ps []string, err error) {
	p := regexp.QuoteMeta(filepath.ToSlash(pattern))
	p = strings.ReplaceAll(p, `\*\*/`, `(?:.*/)?`)
	p = strings.ReplaceAll(p, `\*\*`, `.*`)
	p = strings.ReplaceAll(p, `\*`, `[^/]*`)
	re, err := regexp.Compile(`^` + p + `$`)
	if err != nil {
		return nil, err
	}
	err = fs.WalkDir(vfs, root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		} else if re.MatchString(filepath.ToSlash(path)) {
			ps = append(ps, path)
		}
		return nil
	})
	return ps, err
}
