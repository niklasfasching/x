package usenet

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
)

// https://datatracker.ietf.org/doc/html/rfc3977
// https://datatracker.ietf.org/doc/html/rfc4643

type Pool struct {
	URL   string
	Conns chan *Conn
	context.Context
	Close func()
}

type Conn struct {
	*textproto.Conn
	tc net.Conn
}

type Msg struct {
	ID     string
	Offset int64
	Size   int64
	Data   []byte
}

type Err struct{ error }

func Errorf(format string, args ...any) error { return Err{fmt.Errorf(format, args...)} }

var cmdTimeout = 20 * time.Second

func NewPool(ctx context.Context, providerURL string, n int) (*Pool, error) {
	ctx, cancel := context.WithCancel(ctx)
	g, p := errgroup.Group{}, &Pool{
		URL:     providerURL,
		Conns:   make(chan *Conn, n),
		Context: ctx,
		Close:   cancel,
	}
	for range n {
		g.Go(func() error {
			c, err := p.NewConn()
			if err != nil {
				return err
			}
			p.Conns <- c
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		cancel()
		return nil, err
	}
	return p, nil
}

func (p *Pool) NewConn() (c *Conn, err error) {
	u, err := url.Parse(p.URL)
	if err != nil {
		return nil, err
	}
	host, user := u.Host, u.User.Username()
	pass, _ := u.User.Password()
	tc, err := new(tls.Dialer).DialContext(p, "tcp", host)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			tc.Close()
		}
	}()
	c = &Conn{textproto.NewConn(tc), tc}
	if _, _, err := c.ReadCodeLine(200); err != nil {
		return nil, fmt.Errorf("connect (expected 200): %w", err)
	} else if err := c.Cmd(381, "authinfo user %s", user); err != nil {
		return nil, fmt.Errorf("authinfo user (expected 381): %w", err)
	} else if err := c.Cmd(281, "authinfo pass %s", pass); err != nil {
		return nil, fmt.Errorf("authinfo pass (expected 281): %w", err)
	}
	return c, nil
}

func (c *Conn) Cmd(code int, format string, args ...any) error {
	if strings.ContainsAny(fmt.Sprint(args...), "\r\n") {
		return fmt.Errorf("invalid args: %q", args)
	}
	id, err := c.Conn.Cmd(format, args...)
	if err != nil {
		return err
	}
	c.StartResponse(id)
	defer c.EndResponse(id)
	_, _, err = c.ReadCodeLine(code)
	return err
}

func (m *Msg) ReadAt(bs []byte, off int64) (int, error) {
	i := int(off - m.Offset)
	if i >= len(m.Data) {
		return 0, io.EOF
	}
	return copy(bs, m.Data[i:]), nil
}

func (m *Msg) Bytes(off int64, l int) []byte {
	relOff := max(0, min(int(off-m.Offset), len(m.Data)))
	relLen := max(relOff, min(int(off-m.Offset)+l, len(m.Data)))
	return m.Data[relOff:relLen]
}

func (p *Pool) StatMsg(ctx context.Context, id string) error {
	return p.WithConn(ctx, func(c *Conn) error {
		if err := c.Cmd(223, "stat <%s>", id); err != nil {
			return missing(fmt.Errorf("stat <%s>: %w", id, err))
		}
		return nil
	})
}

func (p *Pool) GetMsg(ctx context.Context, id string) (m *Msg, err error) {
	return m, p.WithConn(ctx, func(c *Conn) error {
		if err := c.Cmd(222, "body <%s>", id); err != nil {
			return missing(fmt.Errorf("body <%s>: %w", id, err))
		} else if m, err = Decode(c.R); err != nil {
			return fmt.Errorf("yenc: %w", err)
		} else {
			m.ID = id
			return nil
		}
	})
}

func (p *Pool) WithConn(ctx context.Context, f func(*Conn) error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case c := <-p.Conns:
		defer func() { p.Conns <- c }()
		if err := c.do(f); !errors.Is(err, syscall.EPIPE) && !errors.Is(err, io.EOF) &&
			!errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		} else if nc, err := p.NewConn(); err != nil {
			return fmt.Errorf("failed to re-open conn: %w", err)
		} else {
			c.Close()
			c = nc
			return c.do(f)
		}
	}
}

func (c *Conn) do(f func(*Conn) error) error {
	if err := c.tc.SetDeadline(time.Now().Add(cmdTimeout)); err != nil {
		return err
	}
	return f(c)
}

func missing(err error) error {
	if te := (*textproto.Error)(nil); errors.As(err, &te) && te.Code == 430 {
		return Err{err}
	}
	return err
}

func (e Err) Error() string { return e.error.Error() }

func (e Err) Unwrap() error { return e.error }
