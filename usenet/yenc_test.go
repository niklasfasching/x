package usenet

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/niklasfasching/x/snap"
)

func TestYenc(t *testing.T) {
	encBS := Encode([]byte("foo\nbar"), 42, "foo.bar")
	m, err := Decode(bufio.NewReader(bytes.NewReader(encBS)))
	if err != nil {
		t.Fatal("failed to decode", err)
	} else if m.Size != 7 {
		t.Fatalf("size = %d, want 7", m.Size)
	}
	snap.Snap(t, []any{
		strings.Split(string(encBS), "\r\n"), string(m.Data), m.Offset,
	})
}

func TestYencWire(t *testing.T) {
	data := bytes.Repeat([]byte{'.' - 42, '=' - 42, 0, 1, 213, 255}, 2000)
	enc := string(Encode(data, 0, "x"))
	single := strings.NewReplacer("=ypart begin=1 end=12000\r\n", "", " part=1", "",
		"pcrc32=", "crc32=").Replace(enc)
	for _, tc := range []struct {
		name, wire string
		err        bool
	}{
		{"ok", enc, false},
		{"bad crc", strings.Replace(enc, "pcrc32=", "pcrc32=1", 1), true},
		{"last part", strings.NewReplacer("line=128 size=12000", "line=128 size=24000",
			" part=1 pcrc32=", " crc32=00000000 pcrc32=").Replace(enc), false},
		{"huge end", strings.Replace(enc, "end=12000", "end=9223372036854775807", 1), false},
		{"single", single, false},
		{"single bad crc", strings.Replace(single, "crc32=", "crc32=1", 1), true},
	} {
		r := bufio.NewReaderSize(strings.NewReader(tc.wire+"next\r\n"), 64)
		m, err := Decode(r)
		if tc.err != errors.As(err, &Err{}) {
			t.Fatalf("%s: err = %v", tc.name, err)
		} else if !tc.err && !bytes.Equal(m.Data, data) {
			t.Fatalf("%s: data mismatch (%d bytes)", tc.name, len(m.Data))
		} else if rest, _ := r.ReadString('\n'); rest != "next\r\n" {
			t.Fatalf("%s: rest = %q", tc.name, rest)
		}
	}
}

func TestCmdRejectsNewlines(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	c := &Conn{textproto.NewConn(a), a}
	if err := c.Cmd(222, "body <%s>", "x>\r\nquit"); err == nil {
		t.Fatal("expected error")
	}
}

func TestCmdTimeout(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	go io.Copy(io.Discard, b)
	defer func(d time.Duration) { cmdTimeout = d }(cmdTimeout)
	p := &Pool{
		URL:     "nntp://127.0.0.1:1",
		Conns:   make(chan *Conn, 1),
		Context: context.Background(),
	}
	cmdTimeout = 50 * time.Millisecond
	p.Conns <- &Conn{textproto.NewConn(a), a}
	start := time.Now()
	if err := p.StatMsg(p, "x"); err == nil {
		t.Fatal("expected error")
	} else if d := time.Since(start); d > time.Second {
		t.Fatalf("stat took %v", d)
	}
}

func TestMsgErr(t *testing.T) {
	for _, tc := range []struct {
		code    string
		missing bool
	}{
		{"430 No Such Article", true},
		{"480 Authentication required", false},
		{"502 Service unavailable", false},
	} {
		a, b := net.Pipe()
		go func() {
			textproto.NewConn(b).ReadLine()
			b.Write([]byte(tc.code + "\r\n"))
			b.Close()
		}()
		p := &Pool{Conns: make(chan *Conn, 1), Context: context.Background()}
		p.Conns <- &Conn{textproto.NewConn(a), a}
		if _, err := p.GetMsg(p, "x"); errors.As(err, &Err{}) != tc.missing {
			t.Fatalf("%s: err = %v", tc.code, err)
		}
	}
}
