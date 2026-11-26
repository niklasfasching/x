package sq

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDumpLoad(t *testing.T) {
	type V struct {
		ID   int
		Name string
		Data map[string]any
	}
	db1 := newDB(t, V{})
	row1 := V{Name: "Alice", Data: map[string]any{"age": 30, "tags": []any{"a", "b"}}}
	id, err := Insert(db1, "", "vs", row1)
	if err != nil {
		t.Fatal(err)
	}
	row1.ID = int(id)
	dump, err := db1.DumpSQL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	db2 := newDB(t, V{})
	if _, err := db2.Exec(dump["Vs"]); err != nil {
		t.Fatal(err)
	}
	row2, err := QueryOne[V](db2, "SELECT * FROM vs")
	if err != nil {
		t.Fatal(err)
	} else if fmt.Sprint(row1) != fmt.Sprint(row2) {
		t.Fatalf("mismatch: got %#v, want %#v", row2, row1)
	}
}

func TestSchemaAutoTimestamp(t *testing.T) {
	type V struct {
		ID                   int
		Name                 string
		CreatedAt, UpdatedAt time.Time `sq:"AUTO"`
	}
	db := newDB(t, V{})
	t.Run("CreatedAt/UpdatedAt not part of SET", func(t *testing.T) {
		v1 := insert(t, db, "vs", "id", V{Name: "Bob"})
		time.Sleep(time.Second)
		v2 := update[V](t, db, "vs", "id", v1.ID, map[string]any{"Name": "Alice"})
		if d := v2.UpdatedAt.Sub(v1.UpdatedAt); d < 500*time.Millisecond {
			t.Fatalf("expected UpdateAt to default to now: %v", d)
		}
		if d1, d2 := v2.CreatedAt.Sub(v1.CreatedAt), time.Since(v1.CreatedAt); d1 != 0 ||
			d2 > 2*time.Second {
			t.Fatalf("expected CreatedAt to be unchanged now-1s: %v %v %v", v2.CreatedAt, d1, d2)
		}
	})
	t.Run("CreatedAt/UpdatedAt SET to zero value", func(t *testing.T) {
		v1 := insert(t, db, "vs", "id", V{Name: "Bob"})
		time.Sleep(time.Second)
		_, _, kvs := RowMap(V{Name: "Alice"})
		v2 := update[V](t, db, "vs", "id", v1.ID, kvs)
		if d := v2.UpdatedAt.Sub(v1.UpdatedAt); d < 500*time.Millisecond {
			t.Fatalf("UpdatedAt not in Update: expected UpdateAt to default to now: %v", d)
		}
		if d1, d2 := v2.CreatedAt.Sub(v1.CreatedAt), time.Since(v1.CreatedAt); d1 != 0 ||
			d2 > 2*time.Second {
			t.Fatalf("expected CreatedAt to be unchanged now-1s: %v %v %v", v2.CreatedAt, d1, d2)
		}
	})
	t.Run("CreatedAt/UpdatedAt SET to custom value", func(t *testing.T) {
		v1 := insert(t, db, "vs", "id", V{Name: "Bob"})
		time.Sleep(time.Second)
		ts := time.UnixMilli(0)
		_, _, kvs := RowMap(V{Name: "Alice", CreatedAt: ts, UpdatedAt: ts})
		v2 := update[V](t, db, "vs", "id", v1.ID, kvs)
		if v2.CreatedAt.Sub(ts) > 0 || v2.UpdatedAt.Sub(ts) > 0 {
			t.Fatalf("Expected CreatedAt/UpdatedAt to match %v: %v", ts, v2)
		}
	})
}

func TestQueryEmbedded(t *testing.T) {
	type X struct{ UserID, Name string }
	type V struct{ X }
	db := newDB(t, V{}, "PRIMARY KEY(Name)")
	if _, err := Insert(db, "", "vs", V{X{UserID: "id", Name: "name"}}); err != nil {
		t.Fatal(err)
	}
	got, err := QueryOne[V](db, "SELECT UserID, Name FROM vs WHERE Name = ?", "name")
	if err != nil {
		t.Fatal(err)
	} else if got.UserID != "id" || got.Name != "name" {
		t.Fatalf("unexpected row: %#v", got)
	}
}

func insert[T any](t *testing.T, db *DB, table, idK string, v T) T {
	id, err := Insert(db, "", table, v)
	if err != nil {
		t.Fatal(err)
	}
	x, err := QueryOne[T](db, fmt.Sprintf("SELECT * FROM vs WHERE %s = ?", idK), id)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func update[T any](t *testing.T, db *DB, table, idK string, idV any, kvs map[string]any) T {
	err := Update(db, table, idK, idV, kvs)
	if err != nil {
		t.Fatal(err)
	}
	v, err := QueryOne[T](db, fmt.Sprintf("SELECT * FROM vs WHERE %s = ?", idK), idV)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFFW(t *testing.T) {
	tmp := t.TempDir()
	m1 := []string{"CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)"}
	m2 := []string{"CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT, desc TEXT)"}
	m3 := []string{"CREATE TABLE items (id INTEGER PRIMARY KEY, desc TEXT)"}

	t.Run("ffw=0 blocks rebuild", func(t *testing.T) {
		db, _ := New(tmp+"/0.db", m1, nil, 0)
		if _, _, err := Exec(db, "INSERT INTO items (name) VALUES (?)", "test"); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if _, err := New(tmp+"/0.db", m2, nil, 0); err == nil {
			t.Fatalf("expected error")
		}
	})

	t.Run("new migrations apply in place", func(t *testing.T) {
		db, _ := New(tmp+"/a.db", m1, nil, 0)
		if _, _, err := Exec(db, "INSERT INTO items (name) VALUES (?)", "test"); err != nil {
			t.Fatal(err)
		}
		db.Close()
		db, err := New(tmp+"/a.db", []string{"CREATE TABLE tags (name TEXT)", m1[0], "CREATE INDEX items_name ON items(name)"}, nil, 0)
		if err != nil {
			t.Fatalf("expected in-place append, got %v", err)
		}
		if rows, _ := QueryMap[any](db, "SELECT * FROM items"); len(rows) != 1 || rows[0]["name"] != "test" {
			t.Fatalf("expected data preserved: %v", rows)
		}
		db.Close()
	})

	t.Run("ffw=1 allows additive", func(t *testing.T) {
		db, _ := New(tmp+"/1.db", m1, nil, 1)
		Exec(db, "INSERT INTO items (name) VALUES (?)", "test")
		db.Close()
		db, err := New(tmp+"/1.db", m2, nil, 1)
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		rows, _ := QueryMap[any](db, "SELECT * FROM items")
		if len(rows) != 1 || rows[0]["name"] != "test" {
			t.Fatalf("expected data preserved: %v", rows)
		}
		db.Close()
	})

	t.Run("ffw=1 blocks drops", func(t *testing.T) {
		db, _ := New(tmp+"/1b.db", m2, nil, 1)
		db.Close()
		if _, err := New(tmp+"/1b.db", m3, nil, 1); err == nil {
			t.Fatalf("expected forward-only error")
		}
	})

	t.Run("ffw=2 allows drops", func(t *testing.T) {
		db, _ := New(tmp+"/2.db", m2, nil, 2)
		Exec(db, "INSERT INTO items (name, desc) VALUES (?, ?)", "test", "foo")
		db.Close()
		db, err := New(tmp+"/2.db", m3, nil, 2)
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		rows, _ := QueryMap[any](db, "SELECT * FROM items")
		if len(rows) != 1 || rows[0]["desc"] != "foo" {
			t.Fatalf("expected desc preserved, name dropped: %v", rows)
		}
		db.Close()
	})

	t.Run("ffw=2 empty migrations clears data", func(t *testing.T) {
		db, _ := New(tmp+"/2b.db", m1, nil, 2)
		Exec(db, "INSERT INTO items (name) VALUES (?)", "test")
		db.Close()
		db, err := New(tmp+"/2b.db", []string{}, nil, 2)
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		if _, err := QueryMap[any](db, "SELECT * FROM items"); err == nil {
			t.Fatalf("expected items table to be gone")
		}
		db.Close()
	})
}

func TestSandboxHook(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db.sqlite")
	cols := []string{}
	for i := range 101 {
		cols = append(cols, fmt.Sprintf("c%d", i))
	}
	db, err := New(dbPath, []string{
		"CREATE TABLE t(x)",
	}, SandboxHook(10*1024*1024, 10*time.Second), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := InsertMap(db, "", "t", map[string]any{"x": 1}); err != nil {
		t.Fatal(err)
	} else if err := os.MkdirAll(filepath.Join(dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, sql, file, err string
		args                 []any
	}{
		{
			name: "vacuum_into_traversal_denied",
			sql:  "VACUUM INTO ?",
			args: []any{filepath.Join(dir, "sub", "..", "vacuum-escape.sqlite")},
			file: filepath.Join(dir, "vacuum-escape.sqlite"),
			err:  "authorization denied",
		},
		{
			name: "attach_traversal_denied",
			sql:  "ATTACH DATABASE ? AS ext",
			args: []any{filepath.Join(dir, "sub", "..", "attach-escape.sqlite")},
			file: filepath.Join(dir, "attach-escape.sqlite"),
			err:  "not authorized",
		},
		{
			name: "pragma_temp_store_directory_denied",
			sql:  "PRAGMA temp_store_directory='/tmp/escape'",
			err:  "not authorized",
		},
		{
			name: "pragma_writable_schema_denied",
			sql:  "PRAGMA writable_schema=ON",
			err:  "not authorized",
		},
		{
			name: "create_virtual_table_denied",
			sql:  "CREATE VIRTUAL TABLE v USING fts5(x)",
			err:  "not authorized",
		},
		{
			name: "load_extension_denied",
			sql:  "SELECT load_extension('x')",
			err:  "not authorized",
		},
		{
			name: "too_many_columns_denied",
			sql:  "CREATE TABLE too_many(" + strings.Join(cols, ",") + ")",
			err:  "too many columns",
		},
		{
			name: "allowed_pragma_journal_mode",
			sql:  "PRAGMA journal_mode=wal",
		},
		{
			name: "allowed_pragma_table_info",
			sql:  "PRAGMA table_info('t')",
		},
		{
			name: "allowed_pragma_busy_timeout",
			sql:  "PRAGMA busy_timeout=5000",
		},
		{
			name: "allowed_update",
			sql:  "UPDATE t SET x = 2 WHERE x = 1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(tc.sql, tc.args...)
			if tc.err != "" && err != nil {
				if !strings.Contains(strings.ToLower(err.Error()), tc.err) {
					t.Fatalf("expected error ~%q, got %v", tc.err, err)
				}
			} else if err != nil || tc.err != "" {
				t.Fatalf("unexpected (lack of) error for %q: %v/%q", tc.sql, err, tc.err)
			}
			if tc.file != "" {
				if _, statErr := os.Stat(tc.file); !os.IsNotExist(statErr) {
					t.Fatalf("unexpected file state for %q: %v", tc.file, statErr)
				}
			}
		})
	}
	t.Run("ffw_rebuild_allows_self_attach", func(t *testing.T) {
		path := filepath.Join(dir, "ffw.sqlite")
		m1 := []string{"CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)"}
		m2 := []string{"CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT, desc TEXT)"}
		db, err := New(path, m1, SandboxHook(10*1024*1024, 10*time.Second), 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := Exec(db, "INSERT INTO items (name) VALUES (?)", "test"); err != nil {
			t.Fatal(err)
		} else if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db, err = New(path, m2, SandboxHook(10*1024*1024, 10*time.Second), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, err := QueryMap[any](db, "SELECT * FROM items")
		if err != nil {
			t.Fatal(err)
		} else if len(rows) != 1 || rows[0]["name"] != "test" {
			t.Fatalf("expected data preserved: %v", rows)
		}
	})
}

func newDB[T any](t *testing.T, v T, rest ...string) *DB {
	t.Helper()
	f, err := os.CreateTemp("", "test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(f.Name()) })
	migrations := []string{Schema(v, rest...), ``}
	db, err := New(f.Name(), migrations, nil, 0)
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
