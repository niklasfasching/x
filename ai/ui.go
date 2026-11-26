package ai

import (
	"context"
	"encoding/json/v2"
	"io"
	"log"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/niklasfasching/x/web/htmpl"
	"github.com/niklasfasching/x/web/ws"
)

type SessionStore[S ChatStore] struct {
	Sessions    map[string]*Session
	PingTimeout time.Duration
	Template    *htmpl.Template
	Store       S
	Loop        func(context.Context, *Chat, func(Message, int) error, Message) error
	sync.Mutex
}

func Loop(ctx context.Context, ch *Chat, onMsg func(Message, int) error, input Message) error {
	return ch.Loop(ctx, onMsg, input)
}

type ChatStore interface {
	List() ([]ChatMeta, error)
	Meta(id string) (ChatMeta, error)
	Load(ctx context.Context, id string) (*Chat, error)
	SaveMeta(*Chat) error
	Append(id string, msgs ...Message) error
	Truncate(id string, n int) error
	Replace(id string, msgs []Message) error
}

type Session struct {
	*Chat
	*ws.Conn
	Template *htmpl.Template
	Ctx      context.Context
	Cancel   context.CancelFunc
	LoopLock sync.Mutex
	refs     int
	sync.Mutex
}

func (s *SessionStore[S]) ServeChat(w http.ResponseWriter, r *http.Request, id string) {
	if name := path.Base(r.URL.Path); name == "ai-chat.mjs" {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		if err := s.Template.ExecuteTemplate(w, "ai-chat.mjs", r); err != nil {
			http.Error(w, err.Error(), 500)
		}
		return
	}
	sc, err := s.Get(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if r.Header.Get("Upgrade") != "websocket" {
		if err := s.Template.ExecuteTemplate(w, "ai-chat", r); err != nil {
			http.Error(w, err.Error(), 500)
		}
		return
	}
	ws.Handler(func(c *ws.Conn) {
		since, _ := strconv.Atoi(r.URL.Query().Get("since"))
		if err := s.ServeWS(sc, c, since); err != nil {
			log.Println("serveChat", err)
		}
	}, s.PingTimeout, s.PingTimeout/3).ServeHTTP(w, r)
}

func (s *SessionStore[S]) Evict(id string) {
	s.Lock()
	sc := s.Sessions[id]
	delete(s.Sessions, id)
	s.Unlock()
	if sc == nil {
		return
	}
	sc.Lock()
	cancel := sc.Cancel
	sc.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *SessionStore[S]) Get(ctx context.Context, id string) (*Session, error) {
	s.Lock()
	defer s.Unlock()
	if s.Sessions == nil {
		s.Sessions = map[string]*Session{}
	}
	sc := s.Sessions[id]
	if sc == nil {
		ch, err := s.Store.Load(ctx, id)
		if err != nil {
			return nil, err
		}
		sc = &Session{Chat: ch, Template: s.Template}
		s.Sessions[id] = sc
	}
	return sc, nil
}

func (s *SessionStore[S]) Peek(id string) *Session {
	s.Lock()
	defer s.Unlock()
	return s.Sessions[id]
}

func (s *Session) IsActive() bool {
	s.Lock()
	defer s.Unlock()
	return s.Ctx != nil && s.Ctx.Err() == nil
}

func (s *SessionStore[S]) ServeWS(sc *Session, c *ws.Conn, since int) error {
	s.Lock()
	sc.refs++
	s.Unlock()
	defer func() {
		s.Lock()
		defer s.Unlock()
		if sc.refs--; sc.refs == 0 {
			delete(s.Sessions, sc.ID)
		}
	}()
	sc.Lock()
	sc.Conn = c
	msgs, cancel := sc.Chat.Messages[min(max(since, 0), len(sc.Chat.Messages)):], sc.Cancel
	in := struct {
		Text   string        `json:"text"`
		Images []ImageSource `json:"images"`
	}{}
	sc.Unlock()
	_ = sc.Send("ai-messages", msgs, nil)
	if since == 0 {
		_ = sc.Send("ai-usage", sc.Chat.Usage(), nil)
	}
	if err := sc.Send("ai-messages", nil, &in); err != nil {
		return err
	} else if cancel != nil {
		cancel()
	}
	sc.Lock()
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), "ai/ui", sc.Send))
	sc.Ctx, sc.Cancel = ctx, cancel
	sc.Unlock()
	sc.LoopLock.Lock()
	defer sc.LoopLock.Unlock()
	if in.Text == "" && len(in.Images) == 0 {
		cancel()
		_ = sc.Send("ai-messages", nil, nil)
		return nil
	}
	err := s.Loop(ctx, sc.Chat, func(m Message, i int) error {
		switch i {
		case -1:
			return s.Store.Append(sc.ID, m)
		case -2:
			return s.Store.SaveMeta(sc.Chat)
		default:
			_ = sc.Send("ai-block", map[string]any{"Role": m.Role, "Block": m.Content[i]}, nil)
			return nil
		}
	}, Msg("user", in.Text, in.Images...))
	cancel()
	_ = sc.Send("ai-usage", sc.Chat.Usage(), nil)
	_ = sc.Send("ai-messages", nil, nil)
	return err
}

func (s *Session) Send(name string, data, v any) error {
	w, status := &strings.Builder{}, "busy"
	if err := s.Template.ExecuteTemplate(w, name, data); err != nil {
		return err
	} else if s.Ctx == nil || s.Ctx.Err() != nil {
		status = "ready"
	}
	s.Lock()
	c := s.Conn
	s.Unlock()
	msg := map[string]any{"html": w.String(), "status": status, "since": len(s.Chat.Messages)}
	if c == nil {
		return io.EOF
	} else if bs, err := json.Marshal(msg); err != nil {
		return err
	} else if err := c.Send(string(bs)); v == nil || err != nil {
		return err
	} else if bs, err := c.Receive(); err != nil {
		return err
	} else if err := json.Unmarshal(bs, v); err != nil {
		return err
	}
	return nil
}

func SendUI(ctx context.Context, name string, data, v any) error {
	return ctx.Value("ai/ui").(func(string, any, any) error)(name, data, v)
}
