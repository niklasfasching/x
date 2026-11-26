package git

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestGit(t *testing.T) {
	workDir, gitDir := initRepo(t, map[string]string{
		"README.md": "hello world",
	})
	r := &Remote{Client: &Shell{gitDir}, Repo: gitDir}
	refs, err := r.ListRemote()
	if err != nil {
		t.Fatalf("ListRemote failed: %v", err)
	}
	main := refs["refs/heads/main"]
	if !commitHashRe.MatchString(main) {
		t.Fatalf("invalid commit hash for main: %v", refs)
	}
	mainCommit, err := r.Fetch("main")
	if err != nil {
		t.Fatalf("Fetch failed: %v", err)
	} else if mainCommit.Hash != main {
		t.Fatalf("Mismatched hash: %s != %s", mainCommit.Hash, main)
	}
	c, err := r.NewCommit("main", "message", "yolo")
	if err != nil {
		t.Fatalf("NewCommit failed: %v", err)
	} else if c.Parent.Hash != mainCommit.Hash {
		t.Fatalf("Mismatched parent hash: %s != %s", c.Parent.Hash, mainCommit.Hash)
	} else if c.Meta["message"] != "yolo" {
		t.Fatalf("Mismatched commit message: %s", c.Meta)
	}

	// Unchanged should not be added
	c.Add("README.md", []byte("hello world"))
	if len(c.Objects) != 0 {
		t.Fatalf("Unexpectedly treated as changed")
	} else if _, isEmpty := c.PackData("/"); !isEmpty {
		t.Fatalf("Unexpectedly reported not empty")
	}
	// Changed files should be added and pushed correctly
	c.Add("NOTES.md", []byte("hello world!!!"))
	if packData, isEmpty := c.PackData("/"); isEmpty {
		t.Fatalf("Unexpectedly reported empty")
	} else if err := r.Push("main", c, packData); err != nil {
		t.Fatalf("Failed to push: %v", err)
	}
	assertRepo(t, workDir, map[string]string{
		"README.md": "hello world",
		"NOTES.md":  "hello world!!!",
	})
}

func TestPushDir(t *testing.T) {
	workDirSub, gitDirSub := initRepo(t, map[string]string{
		"README.md":     "in /",
		"foo/README.md": "in /foo",
	})
	if err := os.Symlink("README.md", filepath.Join(workDirSub, "LINK.md")); err != nil {
		t.Fatalf("Failed to create symlink: %v", err)
	}
	run(t, workDirSub, `git add . -A && git commit -m "link"`)

	rSub := &Remote{Client: &Shell{gitDirSub}, Repo: gitDirSub}
	cSub, err := rSub.NewCommit("main")
	if err != nil {
		t.Fatalf("NewCommit failed: %v", err)
	}
	cSub.Add("bar/README.md", []byte("in /bar"))
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "target.txt"), []byte("target"), 0644); err != nil {
		t.Fatalf("Failed to create target: %v", err)
	} else if err := os.Symlink("target.txt", filepath.Join(src, "link.txt")); err != nil {
		t.Fatalf("Failed to create symlink: %v", err)
	} else if err := cSub.AddDir("bar/links", src, nil); err != nil {
		t.Fatalf("AddDir failed: %v", err)
	}
	packDataBarOnly, isEmpty := cSub.PackData("bar")
	if isEmpty {
		t.Fatalf("PackData('bar') unexpectedly empty")
	} else if err := rSub.Push("main", cSub, packDataBarOnly); err != nil {
		t.Fatalf("Push failed: %v", err)
	}
	run(t, workDirSub, `git reset --hard`)
	if target, err := os.Readlink(filepath.Join(workDirSub, "LINK.md")); err != nil || target != "README.md" {
		t.Fatalf("Mismatched parent symlink: %q, %v", target, err)
	}
	if target, err := os.Readlink(filepath.Join(workDirSub, "bar/links/link.txt")); err != nil || target != "target.txt" {
		t.Fatalf("Mismatched added symlink: %q, %v", target, err)
	}
	assertRepo(t, workDirSub, map[string]string{
		// everythting outside bar/ is preserved from the parent commit
		"README.md":            "in /",
		"LINK.md":              "in /",
		"foo/README.md":        "in /foo",
		"bar/README.md":        "in /bar",
		"bar/links/target.txt": "target",
		"bar/links/link.txt":   "target",
	})
}

func TestTreeOrder(t *testing.T) {
	workDir, gitDir := initRepo(t, map[string]string{"README.md": "hello"})
	run(t, workDir, `git config receive.fsckObjects true && git config receive.unpackLimit 1`)
	r := &Remote{Client: &Shell{gitDir}, Repo: gitDir}
	c, err := r.NewCommit("main")
	if err != nil {
		t.Fatalf("NewCommit failed: %v", err)
	}
	c.Add("foo/bar", []byte("in dir"))
	c.Add("foo.yaml", []byte("next to dir"))
	c.Add("foo-bar", []byte("next to dir"))
	c.Add("foo0", []byte("after dir"))
	packData, _ := c.PackData("/")
	if err := r.Push("main", c, packData); err != nil {
		t.Fatalf("Push failed: %v", err)
	}
}

func TestPushRejected(t *testing.T) {
	workDir, gitDir := initRepo(t, map[string]string{"README.md": "hello"})
	run(t, workDir, `printf '#!/bin/sh\nexit 1\n' > .git/hooks/pre-receive && chmod +x .git/hooks/pre-receive`)
	r := &Remote{Client: &Shell{gitDir}, Repo: gitDir}
	c, err := r.NewCommit("main")
	if err != nil {
		t.Fatalf("NewCommit failed: %v", err)
	}
	c.Add("foo", []byte("foo"))
	packData, _ := c.PackData("/")
	if err := r.Push("main", c, packData); err == nil {
		t.Fatalf("Push unexpectedly succeeded")
	}
}

func TestPushGitHub(t *testing.T) {
	path, ref, key := os.Getenv("GH_PATH"), os.Getenv("GH_REF"), os.Getenv("GH_KEY")
	if key == "" || ref == "" || path == "" {
		// ssh-keygen -t ed25519 -f test_key -N "" -q
		// Add test_key.pub to github repo deploy keys with write permissions
		// GH_KEY=$(cat test_key), GH_PATH=<owner>/<repo>/<dir>, GH_REF=main
		t.Skip("Skip unless GH_* env vars are set")
	}
	err := PushGitHub(path, ref, []byte(key), func(c *Commit) error {
		c.Add("foo/foo", []byte("foo"))
		c.Add("bar/bar", []byte("bar"))
		c.Add("baz", []byte("baz"))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func initRepo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "git-test")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("Failed to clean dir: %v", dir)
		}
	})
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0755); err != nil {
			t.Fatalf("Failed to create dir for %s: %v", name, err)
		} else if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatalf("Failed to create %s: %v", name, err)
		}
	}
	run(t, dir, `git init -b main && git add . -A && git commit -m "init"`)
	return dir, filepath.Join(dir, ".git")
}

func assertRepo(t *testing.T, dir string, files map[string]string) {
	run(t, dir, `git reset --hard`)
	err := filepath.Walk(dir, func(path string, f fs.FileInfo, err error) error {
		if f.Name() == ".git" && f.IsDir() {
			return filepath.SkipDir
		} else if f.IsDir() {
			return nil
		}
		relPath, _ := filepath.Rel(dir, path)
		if expected, ok := files[relPath]; !ok {
			t.Fatalf("Unexpected file: %q", relPath)
		} else {
			if bs, err := os.ReadFile(path); err != nil {
				t.Fatalf("Failed to read %q: %v", f.Name(), err)
			} else if string(bs) != expected {
				t.Fatalf("Mismatched %q: %q != %q", f.Name(), string(bs), expected)
			}
			delete(files, relPath)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("Missing: %v", files)
	}
}

func run(t *testing.T, dir, script string) {
	t.Helper()
	cmd := exec.Command("bash", "-c", "set -euo pipefail;\n"+script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=go",
		"GIT_AUTHOR_EMAIL=go@git",
		"GIT_COMMITTER_NAME=go",
		"GIT_COMMITTER_EMAIL=go@git",
	)
	if testing.Verbose() {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Script failed: %v", err)
	}
}
