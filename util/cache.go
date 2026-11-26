package util

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

var fileCacheFlight singleflight.Group

type FileCache[T any] struct {
	Path, Ext string
	Timeout   time.Duration
}

type fileCacheEntry[T any] struct {
	Key   string
	Value T
}

type RingCache[K comparable, V any] struct {
	fn func(context.Context, K) (V, error)
	vs map[K]V
	ks []K
	n  int
	singleflight.Group
	sync.Mutex
}

func NewFileCache[T any](dir, key, ext string, timeout time.Duration) (*FileCache[T], error) {
	if dir == "-" {
		return &FileCache[T]{"-", ext, timeout}, nil
	}
	path := filepath.Join(dir, key)
	return &FileCache[T]{path, ext, timeout}, os.MkdirAll(path, os.ModePerm)
}

func (c *FileCache[T]) Get(k string, f func() (T, error)) (T, error) {
	if c.Path == "-" {
		return f()
	}
	h := sha256.New()
	h.Write([]byte(k))
	p := filepath.Join(c.Path, fmt.Sprintf("%x%s", h.Sum(nil), c.Ext))
	fi, err := os.Stat(p)
	if ok := err == nil && (c.Timeout < 0 || time.Now().Sub(fi.ModTime()) < c.Timeout); ok {
		if f, err := os.Open(p); err == nil {
			defer f.Close()
			d, e := gob.NewDecoder(f), fileCacheEntry[T]{}
			if err := d.Decode(&e); err == nil {
				return e.Value, nil
			}
			if _, err := f.Seek(0, 0); err != nil {
				return *new(T), err
			}
			d, v := gob.NewDecoder(f), *new(T)
			return v, d.Decode(&v)
		}
	}
	r, err, _ := fileCacheFlight.Do(p, func() (any, error) {
		b := &bytes.Buffer{}
		if v, err := f(); err != nil {
			return v, err
		} else if err := gob.NewEncoder(b).Encode(fileCacheEntry[T]{k, v}); err != nil {
			return v, nil
		} else if err := os.WriteFile(p, b.Bytes(), 0644); err != nil {
			return v, nil
		} else {
			return v, nil
		}
	})
	v, _ := r.(T)
	return v, err
}

func (c *FileCache[T]) Delete(k string) error {
	if c.Path == "-" {
		return nil
	}
	h := sha256.New()
	h.Write([]byte(k))
	p := filepath.Join(c.Path, fmt.Sprintf("%x%s", h.Sum(nil), c.Ext))
	err := os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (c *FileCache[T]) Map() map[string]T {
	if c.Path == "-" {
		return map[string]T{}
	}
	es, err := os.ReadDir(c.Path)
	if err != nil {
		return map[string]T{}
	}
	out := map[string]T{}
	for _, e := range es {
		if e.IsDir() || filepath.Ext(e.Name()) != c.Ext {
			continue
		}
		if fi, err := e.Info(); err != nil || c.Timeout >= 0 && time.Since(fi.ModTime()) >= c.Timeout {
			continue
		}
		if f, err := os.Open(filepath.Join(c.Path, e.Name())); err == nil {
			defer f.Close()
			d, v := gob.NewDecoder(f), fileCacheEntry[T]{}
			if d.Decode(&v) == nil {
				out[v.Key] = v.Value
			}
		}
	}
	return out
}

func NewRingCache[K comparable, V any](n int, fn func(context.Context, K) (V, error)) *RingCache[K, V] {
	return &RingCache[K, V]{
		fn: fn,
		n:  n,
		vs: make(map[K]V, n),
		ks: make([]K, 0, n),
	}
}

func (c *RingCache[K, V]) Get(ctx context.Context, k K) (V, error) {
	if ctx.Err() != nil {
		return *new(V), ctx.Err()
	}
	c.Lock()
	v, ok := c.vs[k]
	if ok {
		c.touch(k)
	}
	c.Unlock()
	if ok {
		return v, nil
	}
	r, err, _ := c.Do(fmt.Sprintf("%v", k), func() (any, error) { return c.fn(ctx, k) })
	if err != nil {
		return *new(V), err
	}
	c.Lock()
	if _, ok := c.vs[k]; ok {
		c.touch(k)
	} else {
		c.vs[k], c.ks = r.(V), append(c.ks, k)
	}
	for len(c.ks) > c.n {
		delete(c.vs, c.ks[0])
		c.ks = c.ks[1:]
	}
	c.Unlock()
	return r.(V), nil
}

func (c *RingCache[K, V]) Peek(k K) (V, bool) {
	c.Lock()
	defer c.Unlock()
	v, ok := c.vs[k]
	return v, ok
}

func (c *RingCache[K, V]) touch(k K) {
	if i := slices.Index(c.ks, k); i != -1 {
		c.ks = append(append(c.ks[:i], c.ks[i+1:]...), k)
	}
}
