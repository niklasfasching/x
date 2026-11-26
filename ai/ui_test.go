package ai

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/niklasfasching/x/headless"
	"github.com/niklasfasching/x/snap"
)

type testVFS struct{ fstest.MapFS }

func (testVFS) Write(string, []byte) error { return nil }

type testStore struct {
	ch     *Chat
	append func(string, ...Message) error
}

func (s testStore) Load(context.Context, string) (*Chat, error) { return s.ch, nil }
func (s testStore) List() ([]ChatMeta, error)                   { return []ChatMeta{s.ch.ChatMeta}, nil }
func (s testStore) Meta(string) (ChatMeta, error)               { return s.ch.ChatMeta, nil }
func (s testStore) SaveMeta(*Chat) error                        { return nil }
func (s testStore) Truncate(string, int) error                  { return nil }
func (s testStore) Replace(string, []Message) error             { return nil }
func (s testStore) Append(id string, msgs ...Message) error {
	if s.append != nil {
		return s.append(id, msgs...)
	}
	return nil
}

func TestLoop(t *testing.T) {
	RunTest(t, func(m Message, i int) error {
		t.Log(m, i)
		return nil
	}, "hello", "read foo.txt")
}

func TestUILoop(t *testing.T) {
	snaps := map[string]string{}
	Models[t.Name()] = MockAPI{
		Replier(`^hello$`, func(context.Context, []string) []Block {
			return append(
				Msg("assistant", "world").Content,
				Use("eval", `{"JS":"chat.shadowRoot.getAnimations().filter(a => a.effect.getComputedTiming().endTime < Infinity).forEach(a => a.finish()); aiSnap('after', __snap__(chat.shadowRoot.getElementById('log')))"}`))
		}),
		Replier(`^<eval>ok$`, func(context.Context, []string) []Block {
			return Msg("assistant", "done").Content
		}),
	}
	ch := &Chat{
		ChatMeta: ChatMeta{Model: t.Name()},
		Tools: []Tool{Func("eval", "run js", func(ctx context.Context, req struct {
			JS string
		}) Block {
			if err := SendUI(ctx, "ai-eval", template.JS(req.JS), nil); err != nil {
				return Error(err, "eval failed")
			}
			return Text("ok", "")
		})},
	}
	store := &SessionStore[testStore]{
		PingTimeout: 10 * time.Second,
		Template:    NewTemplate(),
		Store:       testStore{ch, nil},
		Loop:        Loop,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		store.ServeChat(w, r, "test")
	}))
	defer srv.Close()
	headless.PinFonts(t)
	h, err := headless.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = h.Open(srv.URL, func(s *headless.Session) error {
		if err := s.SetDeviceMetrics(390, 844); err != nil {
			return err
		}
		s.Bind("aiSnap", func(name, html string) { snaps[name] = html })
		if err := s.EvalWait(ctx, `document.querySelector("ai-chat")?.ws?.readyState === WebSocket.OPEN ? true : null`, 50*time.Millisecond); err != nil {
			return err
		}
		if err := s.Eval(ctx, `window.__snap__ = `+headless.SnapshotJS+`; null`, nil); err != nil {
			return err
		}
		if err := s.Eval(ctx, `(() => {
			const c = document.querySelector("ai-chat");
			const p = c.shadowRoot.getElementById("prompt");
			p.value = "hello";
			p.form.requestSubmit();
		})(); null`, nil); err != nil {
			return err
		}
		return s.EvalWait(ctx, `document.querySelector("ai-chat").shadowRoot.querySelector("#log").textContent.includes("done") ? true : null`, 50*time.Millisecond)
	})
	if err != nil {
		t.Fatal(err)
	}
	snap.Snap(t, snaps)
}

func RunTest(t *testing.T, f func(Message, int) error, msgs ...string) *Chat {
	vfs := testVFS{fstest.MapFS{"foo.txt": {Data: []byte("contents of foo.txt")}}}
	Models[t.Name()] = MockAPI{
		Replier(`^hello$`, func(context.Context, []string) []Block {
			return Msg("assistant", "world").Content
		}),
		Replier(`^read (.+)$`, func(_ context.Context, m []string) []Block {
			return []Block{Use("read", `{"Path":"`+m[1]+`"}`)}
		}),
		Replier(`^<read>(.+)`, func(_ context.Context, m []string) []Block {
			return Msg("assistant", fmt.Sprintf("read: %q", m[1])).Content
		}),
	}
	c := &Chat{ChatMeta: ChatMeta{Model: t.Name()}, Tools: []Tool{ReadTool(vfs)}}
	for _, m := range msgs {
		if err := c.Loop(t.Context(), f, Msg("user", m)); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("MANUAL") != "" {
		store := &SessionStore[testStore]{
			PingTimeout: 10 * time.Second,
			Template:    NewTemplate(),
			Store:       testStore{c, nil},
			Loop:        Loop,
		}
		t.Log("Listening on http://localhost:4000")
		http.ListenAndServe(":4000", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			store.ServeChat(w, r, "manual")
		}))
	} else {
		for i := range c.Messages {
			c.Messages[i].Time, c.Messages[i].Duration = time.Time{}, 0
		}
		snap.Snap(t, c.Messages)
	}
	return c
}
