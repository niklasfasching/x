package smtp

import (
	"bufio"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"github.com/niklasfasching/x/soup"
	"github.com/niklasfasching/x/systemd"
	"golang.org/x/net/html"
)

type Mail struct {
	From, Remote, Body, Text, User string
	Headers                        mail.Header
	To                             []string
}

const smtpMaxDataBytes, smtpMaxAuthDataBytes int64 = 2048 << 10, 64 << 20

type Auth func(remote net.Addr, user, pass string) bool

func Serve(ctx context.Context, port int, auth Auth,
	allowTo func(user, to string) bool, onMail func(Mail) error) error {
	l, err := systemd.Listen("smtp", "tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() { l.Close() })()
	for {
		c, err := l.Accept()
		if err != nil && ctx.Err() != nil {
			return nil
		} else if err != nil {
			return err
		}
		go func() {
			if err := handleSMTP(ctx, c, auth, allowTo, onMail); err != nil && ctx.Err() == nil {
				log.Println("SMTP", c.RemoteAddr(), err)
			}
		}()
	}
}

func handleSMTP(ctx context.Context, c net.Conn, auth Auth,
	allowTo func(user, to string) bool, onMail func(Mail) error) error {
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	r, w := bufio.NewReader(c), bufio.NewWriter(c)
	reply := func(format string, args ...any) error {
		if _, err := fmt.Fprintf(w, format+"\r\n", args...); err != nil {
			return err
		}
		return w.Flush()
	}
	if err := reply("220 k smtp"); err != nil {
		return err
	}
	from, to, user := "", []string{}, ""
	for {
		if err := c.SetDeadline(time.Now().Add(5 * time.Minute)); err != nil {
			return err
		}
		line, err := r.ReadSlice('\n')
		if err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		cmd, arg, _ := strings.Cut(strings.TrimRight(string(line), "\r\n"), " ")
		switch cmd, arg = strings.ToUpper(cmd), strings.TrimSpace(arg); cmd {
		case "HELO", "EHLO":
			if from, to = "", nil; cmd == "EHLO" {
				if err := reply("250-k\r\n250 AUTH PLAIN"); err != nil {
					return err
				}
				continue
			}
		case "AUTH":
			mech, ir, _ := strings.Cut(arg, " ")
			bs, err := base64.StdEncoding.DecodeString(ir)
			xs, msg := strings.Split(string(bs), "\x00"), "535 authentication failed"
			if strings.ToUpper(mech) == "PLAIN" && err == nil && len(xs) == 3 &&
				auth(c.RemoteAddr(), xs[1], xs[2]) {
				user, msg = xs[1], "235 authenticated"
			}
			if err := reply(msg); err != nil {
				return err
			}
			continue
		case "MAIL":
			if !strings.HasPrefix(strings.ToUpper(arg), "FROM:") {
				if err := reply("501 syntax: MAIL FROM:<address>"); err != nil {
					return err
				}
				continue
			} else if a, err := parseSMTPAddress(arg[5:]); err != nil {
				if err := reply("501 syntax: MAIL FROM:<address>"); err != nil {
					return err
				}
				continue
			} else {
				from, to = a.Address, nil
			}
		case "RCPT":
			if from == "" {
				if err := reply("503 need MAIL FROM first"); err != nil {
					return err
				}
				continue
			}
			if !strings.HasPrefix(strings.ToUpper(arg), "TO:") {
				if err := reply("501 syntax: RCPT TO:<address>"); err != nil {
					return err
				}
				continue
			} else if a, err := parseSMTPAddress(arg[3:]); err != nil {
				if err := reply("501 syntax: RCPT TO:<address>"); err != nil {
					return err
				}
				continue
			} else if len(to) >= 100 {
				if err := reply("452 too many recipients"); err != nil {
					return err
				}
				continue
			} else if rcpt := a.Address; !allowTo(user, rcpt) {
				if err := reply("550 relaying denied"); err != nil {
					return err
				}
				continue
			} else {
				to = append(to, a.Address)
			}
		case "DATA":
			if from == "" || len(to) == 0 {
				if err := reply("503 need MAIL FROM/RCPT TO first"); err != nil {
					return err
				}
				continue
			}
			if err := reply("354 end with <CRLF>.<CRLF>"); err != nil {
				return err
			}
			limit := smtpMaxDataBytes
			if user != "" {
				limit = smtpMaxAuthDataBytes
			}
			bs, err := io.ReadAll(io.LimitReader(textproto.NewReader(r).DotReader(), limit+1))
			if err != nil {
				return err
			} else if int64(len(bs)) > limit {
				return reply("552 message too large")
			}
			body := strings.ReplaceAll(string(bs), "\r\n", "\n")
			headers, text := parseMail(body)
			m := Mail{
				From: from, To: to, Remote: c.RemoteAddr().String(), Body: body, User: user,
				Headers: headers, Text: text,
			}
			log.Printf("smtp from=%s to=%s remote=%s", from, strings.Join(to, ","), c.RemoteAddr())
			from, to = "", nil
			if err := onMail(m); err != nil {
				log.Printf("smtp onMail error: %v", err)
				te := &textproto.Error{Code: 451, Msg: "failed to process mail"}
				errors.As(err, &te)
				if err := reply("%d %s", te.Code, strings.ReplaceAll(te.Msg, "\n", " ")); err != nil {
					return err
				}
				continue
			} else if err := reply("250 accepted"); err != nil {
				return err
			}
			continue
		case "QUIT":
			return reply("221 bye")
		default:
			if err := reply("500 unknown command"); err != nil {
				return err
			}
			continue
		}
		if err := reply("250 ok"); err != nil {
			return err
		}
	}
}

func parseSMTPAddress(s string) (*mail.Address, error) {
	s, _, _ = strings.Cut(strings.TrimSpace(s), " ")
	return mail.ParseAddress(s)
}

func parseMail(body string) (mail.Header, string) {
	fallback := strings.TrimSpace(body)
	if _, rest, ok := strings.Cut(body, "\n\n"); ok {
		fallback = strings.TrimSpace(rest)
	}
	m, err := mail.ReadMessage(strings.NewReader(body))
	if err != nil {
		return mail.Header{}, fallback
	}
	headers := m.Header
	if d, err := (&mime.WordDecoder{}).DecodeHeader(headers.Get("Subject")); err == nil && d != "" {
		headers["Subject"] = []string{d}
	}
	decode := func(r io.Reader, enc string) (string, error) {
		switch strings.ToLower(strings.TrimSpace(enc)) {
		case "base64":
			r = base64.NewDecoder(base64.StdEncoding, r)
		case "quoted-printable":
			r = quotedprintable.NewReader(r)
		}
		bs, err := io.ReadAll(r)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(bs)), nil
	}
	var walk func(io.Reader, mail.Header) (string, string)
	walk = func(r io.Reader, h mail.Header) (string, string) {
		mediaType, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
		switch mediaType {
		case "", "text/html", "text/plain":
			text, err := decode(r, h.Get("Content-Transfer-Encoding"))
			if err != nil {
				return "", ""
			} else if mediaType == "text/html" {
				return "", htmlToText(text)
			}
			return text, ""
		default:
			if !strings.HasPrefix(mediaType, "multipart/") || params["boundary"] == "" {
				return "", ""
			}
			mr, plain, html := multipart.NewReader(r, params["boundary"]), "", ""
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				} else if err != nil {
					return plain, html
				}
				pPlain, pHTML := walk(p, mail.Header(p.Header))
				plain, html = cmp.Or(plain, pPlain), cmp.Or(html, pHTML)
				if plain != "" {
					break
				}
			}
			return plain, html
		}
	}
	plain, html := walk(m.Body, headers)
	return headers, cmp.Or(plain, html, fallback)
}

func htmlToText(s string) string {
	n, err := soup.Parse(strings.NewReader(s))
	if err != nil {
		return strings.TrimSpace(s)
	}
	for _, a := range n.All("a[href]") {
		soup.AsHTMLNode(a).AppendChild(&html.Node{
			Type: html.TextNode,
			Data: " (" + a.Attribute("href") + ")",
		})
	}
	if b := n.First("body"); b != nil {
		return b.TrimmedText()
	}
	return n.TrimmedText()
}
