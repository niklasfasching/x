package usenet

import (
	"bufio"
	"bytes"
	"fmt"
	"hash/crc32"
	"strconv"
	"strings"
)

// http://www.yenc.org/yenc-draft.1.3.txt

func Decode(r *bufio.Reader) (*Msg, error) {
	msg, bol, esc, derr := &Msg{}, true, false, error(nil)
	for {
		l, err := r.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull {
			return nil, fmt.Errorf("read: %w", err)
		}
		dot := bol && len(l) > 0 && l[0] == '.'
		if dot {
			l = l[1:]
		}
		if line := bytes.TrimRight(l, "\r\n"); dot && err == nil && len(line) == 0 {
			if derr != nil {
				return nil, derr
			}
			return msg, nil
		} else if bol && bytes.HasPrefix(line, []byte("=y")) {
			if err := msg.header(string(line)); err != nil && derr == nil {
				derr = Err{err}
			}
		} else {
			for _, c := range l {
				if c == '\r' || c == '\n' {
					continue
				} else if esc {
					msg.Data, esc = append(msg.Data, c-106), false
				} else if c == '=' {
					esc = true
				} else {
					msg.Data = append(msg.Data, c-42)
				}
			}
		}
		bol = err == nil
	}
}

func (msg *Msg) header(l string) error {
	xs, m := strings.Fields(l), map[string]string{}
	for _, x := range xs[1:] {
		k, v, _ := strings.Cut(x, "=")
		if k = strings.ToLower(k); k == "name" {
			break
		}
		m[k] = v
	}
	switch cmd := xs[0]; cmd {
	case "=ybegin": // line, size, name, part
		msg.Size, _ = strconv.ParseInt(m["size"], 10, 64)
	case "=ypart": // begin, end [part, total]
		msg.Offset, _ = strconv.ParseInt(m["begin"], 10, 64)
		msg.Offset--
		if end, _ := strconv.ParseInt(m["end"], 10, 64); end > msg.Offset &&
			end-msg.Offset <= 4e6 {
			msg.Data = make([]byte, 0, end-msg.Offset)
		}
	case "=yend": // size, part, pcrc32, crc32
		h := m["pcrc32"]
		if h == "" && msg.Size == int64(len(msg.Data)) {
			h = m["crc32"]
		}
		if crc := crc32.ChecksumIEEE(msg.Data); h != "" {
			if v, err := strconv.ParseUint(h, 16, 32); err != nil || uint32(v) != crc {
				return fmt.Errorf("crc %s != %08x", h, crc)
			}
		}
	default:
		return fmt.Errorf("unexpected %s line", cmd)
	}
	return nil
}

func Encode(bs []byte, off int64, name string) []byte {
	w, col := &bytes.Buffer{}, 0
	fmt.Fprintf(w, "=ybegin part=1 line=128 size=%d name=%s\r\n", len(bs), name)
	fmt.Fprintf(w, "=ypart begin=%d end=%d\r\n", off+1, off+int64(len(bs)))
	for _, b := range bs {
		if col >= 128 {
			w.WriteString("\r\n")
			col = 0
		}
		if b += 42; col == 0 && b == '.' {
			w.WriteByte('.')
		}
		switch b {
		case 0, '\r', '\n', '=':
			w.WriteByte('=')
			b, col = b+64, col+1
		}
		w.WriteByte(b)
		col++
	}
	fmt.Fprintf(w, "\r\n=yend size=%d part=1 pcrc32=%08x\r\n.\r\n", len(bs), crc32.ChecksumIEEE(bs))
	return w.Bytes()
}
