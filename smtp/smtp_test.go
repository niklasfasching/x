package smtp

import "testing"

func TestParseSMTPAddressParameters(t *testing.T) {
	a, err := parseSMTPAddress("<sender@example.com> SIZE=123 BODY=8BITMIME")
	if err != nil || a.Address != "sender@example.com" {
		t.Fatalf("address=%v err=%v", a, err)
	}
}

func TestParseMailKeepsHTMLLinks(t *testing.T) {
	_, text := parseMail("Content-Type: text/html\n\n<p>Hi <a href=\"https://x.y/z\">there</a></p>")
	if want := "Hi there (https://x.y/z)"; text != want {
		t.Fatalf("got %q, want %q", text, want)
	}
}
