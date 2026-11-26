package headless

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestGeneral(t *testing.T) {
	h, _, err := startAndOpen("about:blank", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop()
	// stop browser
	pid := h.cmd.Process.Pid
	if err := h.Stop(); err != nil {
		t.Fatal(err)
	} else if p, err := os.FindProcess(pid); err != nil {
		t.Fatal(err)
	} else if err := p.Signal(syscall.SIGCONT); err != os.ErrProcessDone {
		t.Fatalf("browser still running: %s", err)
	}
}

func TestBind(t *testing.T) {
	h, s, err := startAndOpen("about:blank", func(s *Session) error {
		s.Bind("console.log", func(i int) string {
			return strconv.Itoa(i)
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop()
	s.Bind("binding", func(code int, fail bool) (int, error) {
		if fail {
			return code, fmt.Errorf("fail")
		}
		return code, nil
	})

	voidBindingArg := make(chan int, 1)
	s.Bind("voidBinding", func(arg int) {
		voidBindingArg <- arg
	})
	s.Bind("variadicBinding", func(fail bool, xs ...int) ([]int, error) {
		if fail {
			return nil, fmt.Errorf("fail")
		}
		return xs, nil
	})
	check := func(jsCall, jsExpect string) {
		js := fmt.Sprintf(`
          try {
            const result = await %[1]s;
            %[2]s;
          } catch (result) {
            %[2]s;
          }`, jsCall, jsExpect)
		pass := false
		if err := s.Eval(t.Context(), js, &pass); err != nil {
			t.Fatal(err)
		} else if !pass {
			t.Fatalf("js: '%s' != '%s'", jsCall, jsExpect)
		}
	}

	check(`binding(10, false) `, `result === 10`)
	check(`binding(10, true)`, `result.constructor.name === 'Error' && result.message === 'fail'`)
	check(`binding()`, `result.constructor.name === 'Error' && result.message.includes('wrong number of arguments')`)
	check(`binding(10, true, 20)`, `result.constructor.name === 'Error' && result.message.includes('wrong number of arguments')`)
	check(`console.log(123)`, `result === '123'`)
	check(`variadicBinding(false, 1, 2)`, `JSON.stringify(result) === "[1,2]"`)
	check(`variadicBinding(false)`, `JSON.stringify(result) === "[]"`)
	check(`voidBinding(9001)`, `result === undefined`)
	if arg := <-voidBindingArg; arg != 9001 {
		t.Errorf("bad voidBindingArg: %d", arg)
	}
}

func TestEvalTimeout(t *testing.T) {
	h, s, err := startAndOpen("about:blank", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err = s.Eval(ctx, `await new Promise(() => {})`, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected %v, got %v", context.DeadlineExceeded, err)
	}
}

func TestEvalWait(t *testing.T) {
	h, s, err := startAndOpen("about:blank", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop()
	err = s.Eval(t.Context(), `setTimeout(() => window.x = 1, 25)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	okCtx, okCancel := context.WithTimeout(t.Context(), time.Second)
	defer okCancel()
	if err := s.EvalWait(okCtx, `window.x`, 10*time.Millisecond); err != nil {
		t.Fatalf("wait should succeed: %v", err)
	}
	failCtx, failCancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer failCancel()
	err = s.EvalWait(failCtx, `window.y`, 10*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected %v, got %v", context.DeadlineExceeded, err)
	}
}

func TestAwaitLoad(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/frame" {
			time.Sleep(300 * time.Millisecond)
			fmt.Fprint(w, "<!doctype html><html><body>frame</body></html>")
			return
		}
		fmt.Fprint(w, `<!doctype html><html><body><div id="root"></div><iframe src="/frame"></iframe></body></html>`)
	}))
	defer srv.Close()

	h, s, err := startAndOpen("about:blank", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Await(ctx, "Page.loadEventFired", func() error { return s.Visit(srv.URL) }); err != nil {
		t.Fatal(err)
	} else if state := ""; s.Eval(ctx, `document.readyState`, &state) != nil || state != "complete" {
		t.Fatalf("document state: %q", state)
	}
}

func startAndOpen(url string, f func(*Session) error) (*H, *Session, error) {
	h, err := Start(nil)
	if err != nil {
		return nil, nil, err
	}
	s, err := h.Open(url, f)
	return h, s, err
}
