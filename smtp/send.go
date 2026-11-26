package smtp

import (
	"context"
	"crypto/tls"
	"log"
	"net"
	netsmtp "net/smtp"
	"strings"
	"time"

	"github.com/niklasfasching/x/util"
)

func Send(ctx context.Context, helo, from, to string, msg []byte) error {
	_, domain, _ := strings.Cut(to, "@")
	mxs, err := net.DefaultResolver.LookupMX(ctx, domain)
	if err != nil {
		return err
	}
	host := strings.TrimSuffix(mxs[0].Host, ".")
	conn, err := util.NewPublicDialer(&net.Dialer{Timeout: 30 * time.Second})(ctx, "tcp4", host+":25")
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Minute)); err != nil {
		return err
	}
	c, err := netsmtp.NewClient(conn, host)
	if err != nil {
		return err
	} else if err := c.Hello(helo); err != nil {
		return err
	} else if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host, InsecureSkipVerify: true}); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	} else if err := c.Rcpt(to); err != nil {
		return err
	} else if _, err := c.Text.Cmd("DATA"); err != nil {
		return err
	} else if _, _, err := c.Text.ReadResponse(354); err != nil {
		return err
	}
	w := c.Text.DotWriter()
	if _, err := w.Write(msg); err != nil {
		return err
	} else if err := w.Close(); err != nil {
		return err
	} else if _, reply, err := c.Text.ReadResponse(250); err != nil {
		return err
	} else {
		log.Printf("smtp sent from=%s to=%s: %s", from, to, reply)
	}
	if _, err := c.Text.Cmd("QUIT"); err != nil {
		return err
	}
	_, _, err = c.Text.ReadResponse(221)
	return err
}
