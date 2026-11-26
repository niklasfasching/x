// Package ws wraps x/net/websocket's lower-level frame API to add ping/pong
// keepalive, since its higher-level Message/JSON API does not expose that.
// Deprecated is ok; does what I need and I want to vaoid 3rd party deps where possible.
// see https://github.com/golang/go/issues/18152

package ws

import (
	"io"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

type Conn struct {
	*websocket.Conn
	Timeout, PingInterval time.Duration
	sync.Mutex
}

func Handler(f func(*Conn), timeout, pingInterval time.Duration) websocket.Handler {
	return websocket.Handler(func(conn *websocket.Conn) {
		c := &Conn{conn, timeout, pingInterval, sync.Mutex{}}
		c.SetReadDeadline(time.Now().Add(c.Timeout))
		done := make(chan struct{})
		go c.pingLoop(done)
		defer close(done)
		f(c)
	})
}

func (c *Conn) Send(v any) error {
	c.Lock()
	defer c.Unlock()
	return websocket.Message.Send(c.Conn, v)
}

func (c *Conn) Receive() ([]byte, error) {
	for {
		fr, err := c.NewFrameReader()
		if err != nil {
			return nil, err
		}
		c.SetReadDeadline(time.Now().Add(c.Timeout))
		if fr.PayloadType() == websocket.PongFrame {
			if _, err := io.Copy(io.Discard, fr); err != nil {
				return nil, err
			}
			continue
		} else if fr, err = c.HandleFrame(fr); err != nil {
			return nil, err
		} else if fr == nil {
			continue
		}
		return io.ReadAll(fr)
	}
}

func (c *Conn) Ping() error {
	c.Lock()
	defer c.Unlock()
	if w, err := c.NewFrameWriter(websocket.PingFrame); err != nil {
		return err
	} else if _, err := w.Write(nil); err != nil {
		return err
	} else if err := w.Close(); err != nil {
		return err
	}
	return nil
}

func (c *Conn) pingLoop(done <-chan struct{}) {
	t := time.NewTicker(c.PingInterval)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			c.Ping()
		}
	}
}
