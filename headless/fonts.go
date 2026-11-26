package headless

import (
	_ "embed"
	"os"
	"path/filepath"
	"testing"
)

// Ahem (public domain, https://github.com/Kozea/Ahem): every glyph is a 1em box.
//
//go:embed ahem.ttf
var ahem []byte

// PinFonts makes fontconfig - and thus the browser - resolve every font to Ahem,
// so layout snapshots don't depend on the fonts installed on the machine.
func PinFonts(t testing.TB) {
	dir := t.TempDir()
	conf := `<fontconfig>
  <dir>` + dir + `</dir>
  <cachedir>` + dir + `</cachedir>
  <match><edit name="family" mode="assign" binding="strong"><string>Ahem</string></edit></match>
</fontconfig>`
	if err := os.WriteFile(filepath.Join(dir, "ahem.ttf"), ahem, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fonts.conf"), []byte(conf), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FONTCONFIG_FILE", filepath.Join(dir, "fonts.conf"))
}
