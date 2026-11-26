package rar

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/niklasfasching/x/snap"
)

func TestRARv4(t *testing.T) {
	testRAR(t, "testdata/v4.rar", "4")
}

func TestRARv5(t *testing.T) {
	testRAR(t, "testdata/v5.rar", "5")
}

func TestRARv5Volume(t *testing.T) {
	f, err := os.Open("testdata/v5.part2.rar")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if r, err := Parse(f, 0, ".bar"); err != nil || r.Volume != 1 {
		t.Fatal(r, err)
	}
}

func TestRARv4ServiceBlock(t *testing.T) {
	bs, err := os.ReadFile("testdata/v4.rar")
	if err != nil {
		t.Fatal(err)
	}
	// crc(2) type flags(LONG_BLOCK) headSize(7+4+2) addSize(3) header(2) data(3)
	sub := []byte{0, 0, 0x7a, 0x00, 0x80, 13, 0, 3, 0, 0, 0, 'C', 'M', 'x', 'y', 'z'}
	bs = append(append(append([]byte{}, bs[:20]...), sub...), bs[20:]...)
	if r, err := Parse(bytes.NewReader(bs), 0, ".bar"); err != nil || r.Name != "foo.bar" {
		t.Fatal(r, err)
	}
}

func TestRAREncryptedHeaders(t *testing.T) {
	for name, bs := range map[string][]byte{
		"v4": {'R', 'a', 'r', '!', 0x1a, 7, 0, 0, 0, 0x73, 0x80, 0, 13, 0, 0, 0, 0, 0, 0, 0},
		"v5": {'R', 'a', 'r', '!', 0x1a, 7, 1, 0, 0, 0, 0, 0, 3, 4, 0, 0, 0, 0, 0},
	} {
		if _, err := Parse(bytes.NewReader(bs), 0, ".bar"); err == nil ||
			!strings.Contains(err.Error(), "encrypted headers") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func testRAR(t *testing.T, filename, version string) {
	ensureTestRAR(t, filename, version)
	f, err := os.Open(filename)
	if err != nil {
		t.Fatal("failed to open", err)
	}
	defer f.Close()
	r, err := Parse(f, 0, ".bar")
	if err != nil {
		t.Fatal("failed to parse", err)
	}
	bs := make([]byte, r.Size)
	_, err = r.ReadAt(bs, 0)
	if err != nil {
		t.Fatal("failed to read", err)
	}
	snap.Snap(t, []any{r, r.Name, string(bs)})
}

func ensureTestRAR(t *testing.T, filename, version string) {
	t.Helper()
	if _, err := os.Stat(filename); err == nil {
		return
	}
	cmd := exec.Command("rar", "a",
		"-m0",
		"-ma"+version,
		"-si"+"foo.bar",
		filename)
	cmd.Stdin, cmd.Stderr = strings.NewReader("content of rar v"+version), os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
