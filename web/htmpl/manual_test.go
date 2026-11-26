package htmpl

import (
	"html/template"
	"net/http"
	"os"
	"testing"
)

func TestManualWebLayoutDemo(t *testing.T) {
	if os.Getenv("MANUAL") != "1" {
		t.Skip("Skipping manual test; set MANUAL=1 to run")
	}
	tpl, err := template.New("root").Funcs(DefaultFuncs).ParseFS(os.DirFS(".."),
		"templates/_css/utilities.gohtml",
		"templates/_css/utilities.test.gohtml",
	)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := NewCompiler(ProcessDirectives).Compile(tpl)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if err := ct.ExecuteTemplate(w, "web-layout-demo", nil); err != nil {
			http.Error(w, err.Error(), 500)
		}
	})
	t.Log("Listening on http://127.0.0.1:8081")
	if err := http.ListenAndServe(":8081", mux); err != nil {
		t.Fatal(err)
	}
}
