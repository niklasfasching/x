package sq

/*
#include "sqlite3.h"
#include "stdlib.h"
*/
import "C"

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"reflect"
	"unsafe"

	sqlite3 "github.com/mattn/go-sqlite3"
)

type Blob struct {
	conn *sql.Conn
	blob *C.sqlite3_blob
	Size int64
}

// TODO: mattn/go-sqlite3 does not expose its connection handle; replace the reflect access to
// SQLiteConn.db with the driver's blob api once https://github.com/mattn/go-sqlite3/pull/1083 lands.
func (db *DB) OpenBlob(ctx context.Context, table, column string, rowid int64) (*Blob, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	b := &Blob{conn: conn}
	if err := conn.Raw(func(dc any) error {
		h := (*C.sqlite3)(unsafe.Pointer(reflect.ValueOf(dc.(*sqlite3.SQLiteConn)).Elem().FieldByName("db").Pointer()))
		schema, t, c := C.CString("main"), C.CString(table), C.CString(column)
		defer C.free(unsafe.Pointer(schema))
		defer C.free(unsafe.Pointer(t))
		defer C.free(unsafe.Pointer(c))
		if rc := C.sqlite3_blob_open(h, schema, t, c, C.sqlite3_int64(rowid), 0, &b.blob); rc != C.SQLITE_OK {
			return errors.New(C.GoString(C.sqlite3_errmsg(h)))
		}
		b.Size = int64(C.sqlite3_blob_bytes(b.blob))
		return nil
	}); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return b, nil
}

func (b *Blob) ReadAt(p []byte, off int64) (int, error) {
	n := int(min(int64(len(p)), b.Size-off))
	if n <= 0 {
		return 0, io.EOF
	} else if rc := C.sqlite3_blob_read(b.blob, unsafe.Pointer(&p[0]), C.int(n), C.int(off)); rc != C.SQLITE_OK {
		return 0, errors.New(C.GoString(C.sqlite3_errstr(rc)))
	} else if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (b *Blob) Close() error {
	err := error(nil)
	if rc := C.sqlite3_blob_close(b.blob); rc != C.SQLITE_OK {
		err = errors.New(C.GoString(C.sqlite3_errstr(rc)))
	}
	return errors.Join(err, b.conn.Close())
}
