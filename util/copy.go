package util

import (
	"crypto/sha256"
	"encoding/gob"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/niklasfasching/x/git"
)

type Pipe struct {
	io.Reader
	io.Writer
	*gob.Decoder
	*gob.Encoder
}

type Message struct {
	Path string
	File
	Files map[string]File
}

type File struct {
	Mode os.FileMode
	Size int64
	SHA  string
}

func NewPipe(r io.Reader, w io.Writer) *Pipe {
	return &Pipe{r, w, gob.NewDecoder(r), gob.NewEncoder(w)}
}

func (p *Pipe) Receive() error {
	// TODO: change
	// 1. receive all available
	// 2. check for presence and sameness, request all missing/different
	// 3. for all entries in map that are dir, ensure the dir does not contain ANYTHING
	// apart from the sent files
	dir, n := "", 0
	if err := p.Decode(&dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	lm, err := p.Walk(dir)
	if err != nil {
		return err
	}
	rm, missing := map[string]File{}, []string{}
	if err := p.Decode(&rm); err != nil {
		return err
	}
	for path, fr := range rm {
		if fl, ok := lm[path]; (!ok || fr.SHA != fl.SHA) && fr.Mode&fs.ModeSymlink != 0 {
			n++
			apath := filepath.Join(dir, path)
			if err := os.RemoveAll(apath); err != nil {
				return err
			} else if err := os.MkdirAll(filepath.Dir(apath), 0755); err != nil {
				return err
			} else if err := os.Symlink(fr.SHA, apath); err != nil {
				return err
			}
		} else if !ok || fr.SHA != fl.SHA {
			n++
			missing = append(missing, path)
		} else if ok && fr.Mode != fl.Mode {
			n++
			if err := os.Chmod(filepath.Join(dir, path), fr.Mode); err != nil {
				return err
			}
		}
	}
	if err := p.Encode(missing); err != nil {
		return err
	}
	for _, path := range missing {
		f, apath := rm[path], filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(apath), 0755); err != nil {
			return err
		} else if err := p.receiveFile(apath, f.Mode, f.Size); err != nil {
			return err
		}
	}
	for path := range lm {
		if _, ok := rm[path]; !ok {
			n++
			if err := os.Remove(filepath.Join(dir, path)); err != nil {
				return err
			}
		}
	}
	return p.Encode(n)
}

func (p *Pipe) Send(localDir, remoteDir string) (int, error) {
	if err := p.Encode(remoteDir); err != nil {
		return 0, err
	}
	m, err := p.Walk(localDir)
	if err != nil {
		return 0, err
	} else if err := p.Encode(m); err != nil {
		return 0, err
	}
	missing, n := []string{}, 0
	if err := p.Decode(&missing); err != nil {
		return 0, err
	}
	for _, path := range missing {
		start := time.Now()
		log.Printf("SendFile %s %s", filepath.Join(localDir, path), remoteDir)
		if err := p.sendFile(filepath.Join(localDir, path), m[path].Size); err != nil {
			return 0, err
		}
		log.Printf("%s\n", time.Since(start))
	}
	return n, p.Decode(&n)
}

// TODO: could use modtime rather than sha for comparison
// TODO: delete empty directories if they don't exist on client! otherwise go embed fails
func (p *Pipe) Walk(dir string) (map[string]File, error) {
	m, g, h := map[string]File{}, git.Ignore{}, sha256.New()
	err := g.Walk(dir, func(p string, e os.DirEntry) error {
		fi, err := e.Info()
		if err != nil {
			return err
		}
		rp, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		mode, size, sha := fi.Mode(), fi.Size(), ""
		if mode&fs.ModeSymlink == 0 {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			h.Reset()
			if _, err := io.Copy(h, f); err != nil {
				return err
			}
			sha = string(h.Sum(nil))
		} else {
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			sha = l
		}
		m[rp] = File{mode, size, sha}
		return nil
	})
	return m, err
}

func (p *Pipe) receiveFile(path string, m os.FileMode, n int64) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, m)
	if err != nil {
		return err
	}
	defer f.Close()
	i, err := io.CopyN(f, p, n)
	if err != nil {
		return err
	} else if i != n {
		return fmt.Errorf("bad file copy: %q %v != %v", path, i, n)
	}
	return nil
}

func (p *Pipe) sendFile(path string, n int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	i, err := io.Copy(p, f)
	if err != nil {
		return err
	} else if i != n {
		return fmt.Errorf("bad file copy: %q %v != %v", path, i, n)
	}
	return nil
}
