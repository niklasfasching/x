package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type Browser struct {
	Args map[string]any
	*Session
	*H
}

type Conn struct {
	*json.Decoder
	*json.Encoder
	sync.Mutex
}

func NewConn(r io.Reader, w io.Writer) *Conn {
	return &Conn{Decoder: json.NewDecoder(r), Encoder: json.NewEncoder(w)}
}

func (c *Conn) Call(ctx context.Context, argv ...string) (string, error) {
	c.Lock()
	defer c.Unlock()
	if err := c.Encode(argv); err != nil {
		return "", err
	}
	vs := [2]string{}
	if err := c.Decode(&vs); err != nil {
		return "", err
	} else if vs[1] != "" {
		return vs[0], errors.New(vs[1])
	}
	return vs[0], nil
}

func (b *Browser) Start() error {
	if b.Session != nil {
		return nil
	}
	h, err := Start(b.Args)
	if err != nil {
		return err
	}
	s, err := h.Open("about:blank", nil)
	if err != nil {
		return errors.Join(err, h.Stop())
	}
	// TODO: this should be pulled into Browser.Script
	if err := s.Exec("Page.addScriptToEvaluateOnNewDocument",
		Params{"source": "window.snap = " + SnapshotJS}, nil); err != nil {
		return errors.Join(err, s.Close(), h.Stop())
	}
	b.H, b.Session = h, s
	return nil
}

func (b *Browser) Close() error {
	return errors.Join(b.Session.Close(), b.H.Stop())
}

func (b *Browser) Command(ctx context.Context, argv ...string) (string, error) {
	if len(argv) == 0 {
		return "", fmt.Errorf("missing command")
	}
	cmd, args := argv[0], argv[1:]
	if err := b.Start(); err != nil {
		return "", err
	}
	s := b.Session
	switch cmd {
	// TODO: let's move size into open <url> <size?>
	case "size":
		if len(args) != 2 {
			return "", fmt.Errorf("usage: size width height")
		}
		w, _ := strconv.Atoi(args[0])
		h, _ := strconv.Atoi(args[1])
		return "", s.SetDeviceMetrics(w, h)
	case "open":
		if len(args) != 1 {
			return "", fmt.Errorf("usage: open url")
		}
		if err := s.Exec("Page.setLifecycleEventsEnabled", Params{"enabled": true}, nil); err != nil {
			return "", err
		}
		return "", s.Await(ctx, "Page.loadEventFired", func() error { return s.Visit(args[0]) })
	case "eval":
		if len(args) != 1 {
			return "", fmt.Errorf("usage: eval js")
		}
		v := *new(any)
		if err := s.Eval(ctx, args[0], &v); err != nil {
			return "", err
		}
		if s, ok := v.(string); ok {
			return s, nil
		}
		bs, err := json.Marshal(v)
		return string(bs), err
		// TODO: remove? feels not worth the complexity to just eval?
	case "snap":
		root := ""
		if len(args) == 1 {
			root = args[0]
		}
		out, arg := "", "undefined"
		if root != "" {
			bs, _ := json.Marshal(root)
			arg = string(bs)
		}
		return out, s.Eval(ctx, "snap("+arg+")", &out)
	}
	return "", fmt.Errorf("unknown browser command: %s", cmd)
}

func (b *Browser) Listen(ctx context.Context, sock string, idle time.Duration) error {
	_ = os.Remove(sock)
	l, err := (&net.ListenConfig{}).Listen(ctx, "unix", sock)
	if err != nil {
		return err
	}
	defer func() { _ = errors.Join(l.Close(), os.Remove(sock)) }()
	idleTimer := time.AfterFunc(idle, func() { l.Close() })
	defer idleTimer.Stop()
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
			return nil
		} else if err != nil {
			return err
		}
		// TODO: why ignore err?
		closeBrowser, _ := b.Serve(ctx, c, c)
		_ = c.Close()
		idleTimer.Reset(idle)
		if closeBrowser {
			l.Close()
		}
	}
}

func (b *Browser) Serve(ctx context.Context, r io.Reader, w io.Writer) (bool, error) {
	// TODO: this feels like i duplicates Conn?
	dec, enc := json.NewDecoder(r), json.NewEncoder(w)
	for {
		argv := []string{}
		if err := dec.Decode(&argv); errors.Is(err, io.EOF) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if len(argv) > 0 && argv[0] == "close" {
			return true, enc.Encode([2]string{})
		}
		out, err := b.Command(ctx, argv...)
		resp := [2]string{out, ""}
		if err != nil {
			resp[1] = err.Error()
		}
		if err := enc.Encode(resp); err != nil {
			return false, err
		}
	}
}

func BrowserClient(ctx context.Context, sock string, argv ...string) (string, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("browser daemon not running at %s; open a page first", sock)
		} else if errors.Is(err, syscall.ECONNREFUSED) {
			return "", fmt.Errorf("stale browser socket at %s; remove it or run browser open <url>", sock)
		}
		return "", err
	}
	defer c.Close()
	return NewConn(c, c).Call(ctx, argv...)
}
