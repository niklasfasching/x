package util

import (
	"os"
	"path/filepath"
)

func WriteSymlink(oldname, newname string) error {
	if err := os.MkdirAll(filepath.Dir(newname), 0755); err != nil {
		return err
	} else if err := os.RemoveAll(newname); err != nil {
		return err
	}
	return os.Symlink(oldname, newname)
}
