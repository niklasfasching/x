package container

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

func overlay(lowerDir, dstDir, upperDir, workDir string) {
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", lowerDir, upperDir, workDir)
	mount("", dstDir, "overlay", 0, opts)
}

func mount(srcPath, dstPath, fsType string, flags uintptr, data string) {
	try(syscall.Mount(srcPath, dstPath, fsType, flags, data),
		"mount: failed to mount %q:%q %q %v %q", srcPath, dstPath, fsType, flags, data)
}

func touch(mode os.FileMode, parts ...string) string {
	path := filepath.Join(parts...)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	try(os.WriteFile(path, nil, mode), "failed to touch %q", path)
	return path
}

func mkdir(parts ...string) string {
	dir := filepath.Join(parts...)
	try(os.MkdirAll(dir, 0755), "failed to mkdir %q", dir)
	return dir
}

func copyFile(src, dst string) {
	info, err := os.Stat(src)
	try(err, "stat %q", src)
	data, err := os.ReadFile(src)
	try(err, "read %q", src)
	try(os.WriteFile(dst, data, info.Mode()), "write %q", dst)
}

func copyHash(c CMD, contextDir string) string {
	ps := strings.Fields(c.V)
	if len(ps) < 2 {
		panic(fmt.Errorf("invalid COPY: %q", c.V))
	}
	h := sha256.New()
	for _, src := range ps[:len(ps)-1] {
		srcPath := filepath.Join(contextDir, src)
		if info, err := os.Stat(srcPath); err != nil {
			panic(err)
		} else if info.IsDir() {
			h.Write([]byte(hashDir(srcPath)))
		} else {
			h.Write([]byte(hashFile(srcPath)))
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func hash(s ...string) string {
	h := sha256.New()
	h.Write([]byte(strings.Join(s, "|")))
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

func hashFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func hashDir(dir string) string {
	xs := []string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if info.IsDir() || err != nil {
			return err
		}
		relPath, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		hash := hashFile(path)
		xs = append(xs, fmt.Sprintf("%s %s %s", relPath, info.Mode(), hash))
		return nil
	})
	if err != nil {
		panic(err)
	}
	h := sha256.New()
	sort.Strings(xs)
	for _, s := range xs {
		h.Write([]byte(s))
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func try(err error, tpl string, args ...any) {
	if err != nil {
		panic(fmt.Errorf(tpl+": %w", append(args, err)...))
	}
}
