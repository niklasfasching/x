package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

type frame struct {
	HTML   string `json:"html"`
	Status string `json:"status"`
	Since  int    `json:"since"`
}

func dial(t *testing.T, srvURL, path string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srvURL, "http") + path
	c, err := websocket.Dial(wsURL, "", srvURL)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func recv(t *testing.T, c *websocket.Conn) frame {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	var s string
	if err := websocket.Message.Receive(c, &s); err != nil {
		t.Fatal(err)
	}
	f := frame{}
	if err := json.Unmarshal([]byte(s), &f); err != nil {
		t.Fatalf("unmarshal %q: %v", s, err)
	}
	return f
}

func newTestStore(t *testing.T, ch *Chat) (*SessionStore[testStore], *httptest.Server) {
	t.Helper()
	store := &SessionStore[testStore]{
		PingTimeout: time.Second,
		Template:    NewTemplate(),
		Store:       testStore{ch, nil},
		Loop:        Loop,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/chat/{chat_id}", func(w http.ResponseWriter, r *http.Request) {
		store.ServeChat(w, r, r.PathValue("chat_id"))
	})
	return store, httptest.NewServer(mux)
}

func TestUIProtocol(t *testing.T) {
	for _, tc := range []struct {
		name  string
		seed  []Message // pre-populate chat before connect
		since string    // empty = no since param
		send  string    // empty = don't send a user msg
		want  []string  // substrings expected across received frames (in order)
	}{
		{
			name: "basic exchange",
			send: "hello",
			want: []string{"world"},
		},
		{
			name:  "since replay skips earlier",
			seed:  []Message{Msg("user", "old"), Msg("assistant", "ancient")},
			since: "2",
			want:  []string{}, // nothing to replay past index 2
		},
		{
			name:  "since=0 replays all",
			seed:  []Message{Msg("user", "old"), Msg("assistant", "ancient")},
			since: "0",
			want:  []string{"ancient"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			Models[t.Name()] = MockAPI{Script(Msg("assistant", "world").Content)}
			ch := &Chat{
				ChatMeta: ChatMeta{ID: "test", Model: t.Name()},
				Messages: append([]Message{}, tc.seed...),
			}
			_, srv := newTestStore(t, ch)
			defer srv.Close()

			path := "/chat/test"
			if tc.since != "" {
				path += "?since=" + tc.since
			}
			c := dial(t, srv.URL, path)
			defer c.Close()

			f := recv(t, c)
			if f.Since != len(ch.Messages) {
				t.Errorf("initial since=%d, want %d", f.Since, len(ch.Messages))
			}
			if tc.send == "" {
				for _, want := range tc.want {
					if !strings.Contains(f.HTML, want) {
						t.Errorf("initial frame html=%q missing %q", f.HTML, want)
					}
				}
				return
			}
			if err := websocket.Message.Send(c, `{"text":"`+tc.send+`"}`); err != nil {
				t.Fatal(err)
			}
			// drain until status=ready
			got, busy := []frame{}, false
			for i := 0; i < 10; i++ {
				f := recv(t, c)
				got, busy = append(got, f), busy || f.Status == "busy"
				if busy && f.Status == "ready" {
					break
				}
			}
			joined := ""
			for _, f := range got {
				joined += f.HTML
			}
			if !strings.Contains(joined, "world") {
				t.Errorf("frames missing %q; got %+v", "world", got)
			}
			if got[len(got)-1].Status != "ready" {
				t.Errorf("last frame status=%q, want ready", got[len(got)-1].Status)
			}
		})
	}
}

func TestUIProtocolEviction(t *testing.T) {
	Models[t.Name()] = MockAPI{Script(Msg("assistant", "ok").Content)}
	ch := &Chat{ChatMeta: ChatMeta{ID: "test", Model: t.Name()}}
	store, srv := newTestStore(t, ch)
	defer srv.Close()

	c := dial(t, srv.URL, "/chat/test")
	recv(t, c)
	store.Lock()
	n := len(store.Sessions)
	store.Unlock()
	if n != 1 {
		t.Fatalf("sessions=%d after connect, want 1", n)
	}
	c.Close()
	// Give Serve time to return and run its defer.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		store.Lock()
		n = len(store.Sessions)
		store.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("sessions=%d after disconnect, want 0", n)
}

// TestUIProtocolDisconnectPreservesLoop documents the Android-screen-lock bug:
// if the websocket breaks mid-loop, the Loop's f callback (Session.Send) returns
// an error to Chat.Loop, which aborts. OnMessage (persistence) stops firing for
// any subsequent assistant/tool_result messages. Expected: the loop continues
// independent of the websocket; OnMessage keeps being called.
func TestUIProtocolDisconnectPreservesLoop(t *testing.T) {
	calls, gate := int32(0), make(chan struct{})
	tool := Tool{Name: "t", Description: "", Schema: MapStringArgs(),
		Handler: func(ctx context.Context, b Block) Block {
			return Block{Type: "tool_result", ToolUseID: b.ID, Content: "ok"}
		}}
	Models[t.Name()] = MockAPI{func(ctx context.Context, ch *Chat) ([]Block, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			<-gate // block first reply until ws is closed
			return []Block{Use("t", "{}")}, nil
		}
		return Msg("assistant", "done").Content, nil
	}}
	ch := &Chat{ChatMeta: ChatMeta{ID: "test", Model: t.Name()}, Tools: []Tool{tool}}
	store, srv := newTestStore(t, ch)
	defer srv.Close()
	onMsgs := int32(0)
	store.Store = testStore{ch, func(string, ...Message) error {
		atomic.AddInt32(&onMsgs, 1)
		return nil
	}}

	c := dial(t, srv.URL, "/chat/test")
	recv(t, c)
	if err := websocket.Message.Send(c, `{"text":"hi"}`); err != nil {
		t.Fatal(err)
	}
	// Wait until loop is parked in the first Client.Send call.
	deadline := time.Now().Add(time.Second)
	for atomic.LoadInt32(&calls) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if atomic.LoadInt32(&calls) == 0 {
		t.Fatal("loop never entered Client.Send")
	}
	// Simulate Android screen lock: websocket dies before reply arrives.
	c.Close()
	close(gate)

	// Give the loop time to run both iterations + tool handler.
	deadline = time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&calls) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := atomic.LoadInt32(&calls); got < 2 {
		t.Errorf("Client.Send calls=%d, want >=2 (loop aborted when ws died)", got)
	}
	// User msg + assistant tool_use + user tool_result + assistant text = 4.
	if got := atomic.LoadInt32(&onMsgs); got < 4 {
		t.Errorf("OnMessage calls=%d, want >=4 (persistence stopped after ws died)", got)
	}
}

// TestUIProtocolSendErrorSurfacesToLoop localizes the bug at Session.Send:
// when the underlying websocket is dead, Send returns an error, and because
// Serve wires it through the Loop's callback, Chat.Loop aborts.
func TestUIProtocolSendErrorSurfacesToLoop(t *testing.T) {
	Models[t.Name()] = MockAPI{Script(Msg("assistant", "ok").Content)}
	ch := &Chat{ChatMeta: ChatMeta{ID: "test", Model: t.Name()}}
	_, srv := newTestStore(t, ch)
	defer srv.Close()

	c := dial(t, srv.URL, "/chat/test")
	recv(t, c)
	// Close before sending user text: Serve's initial Send (which awaits a
	// text via Receive) will fail, and Loop never starts. This is the
	// degenerate shape of the same failure mode we want to fix: any Send
	// failure should be absorbed, not propagated into the loop.
	c.Close()

	// Reconnect without sending text; loop should not have been started
	// against a canceled/dead session either.
	c2 := dial(t, srv.URL, "/chat/test")
	defer c2.Close()
	f := recv(t, c2)
	if f.Status != "ready" && f.Status != "busy" {
		t.Errorf("unexpected status %q", f.Status)
	}
}

func TestUIProtocolReconnectPreservesLoop(t *testing.T) {
	// Bare reconnect (no new user text) must NOT cancel an in-flight Loop.
	// Sending new text on the new connection MUST cancel the prior Loop.
	started, release := make(chan struct{}), make(chan struct{})
	calls := 0
	Models[t.Name()] = MockAPI{func(ctx context.Context, ch *Chat) ([]Block, error) {
		calls++
		if calls == 1 {
			close(started)
			select {
			case <-release:
				return Msg("assistant", "late").Content, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return Msg("assistant", "second").Content, nil
	}}
	ch := &Chat{ChatMeta: ChatMeta{ID: "test", Model: t.Name()}}
	_, srv := newTestStore(t, ch)
	defer srv.Close()

	c1 := dial(t, srv.URL, "/chat/test")
	recv(t, c1)
	if err := websocket.Message.Send(c1, `{"text":"hi"}`); err != nil {
		t.Fatal(err)
	}
	<-started

	// Bare reconnect: no text sent. Old loop must remain blocked.
	c1.Close()
	c2 := dial(t, srv.URL, "/chat/test")
	defer c2.Close()
	recv(t, c2)
	select {
	case <-release:
		t.Fatal("release was closed? test bug")
	case <-time.After(100 * time.Millisecond):
		// good: old loop still parked on release
	}

	// New text: prior loop must be canceled; new one runs.
	if err := websocket.Message.Send(c2, `{"text":"go"}`); err != nil {
		t.Fatal(err)
	}
	// drain until ready
	for i := 0; i < 20; i++ {
		if recv(t, c2).Status == "ready" {
			return
		}
	}
	t.Fatal("did not reach ready")
}
