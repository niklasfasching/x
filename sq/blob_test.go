package sq

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"testing"
)

func TestBlob(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "blob.sqlite"), nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	data := bytes.Repeat([]byte("0123456789\x00"), 1000)
	if _, err := db.Exec("CREATE TABLE t (b); INSERT INTO t VALUES (?), (CAST(? AS TEXT))", data, data); err != nil {
		t.Fatal(err)
	}
	for _, rowid := range []int64{1, 2} {
		b, err := db.OpenBlob(context.Background(), "t", "b", rowid)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(io.NewSectionReader(b, 0, b.Size))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("rowid %d: %d bytes, %v", rowid, len(got), err)
		} else if n, err := b.ReadAt(make([]byte, 10), b.Size-5); n != 5 || err != io.EOF {
			t.Fatalf("short read: %d %v", n, err)
		} else if err := b.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.OpenBlob(context.Background(), "t", "b", 3); err == nil {
		t.Fatal("expected error for missing row")
	}
}
