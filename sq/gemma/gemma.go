package gemma

/*
#cgo CFLAGS: -DSQLITE_CORE
#cgo LDFLAGS: -lm
#include <sqlite3.h>
int sqlite3_gemma_init(sqlite3 *db, char **err, const sqlite3_api_routines *api);
static void gemma_register(void) {
    sqlite3_auto_extension((void (*)(void))sqlite3_gemma_init);
}
*/
import "C"

func init() {
	C.gemma_register()
}
