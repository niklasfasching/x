package headless

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type Session struct {
	id          string
	targetID    string
	contextID   atomic.Int64
	uaContextID int
	h           *H
	handlers    map[string][]*Handler
	bindings    map[string]reflect.Value
	Err         chan error
	sync.Mutex
	Response
}

type Handler struct {
	reflect.Value
	C chan message
}

func (s *Session) HandleContext(ctx context.Context, method string, f any) {
	cancel := s.Handle(method, f)
	<-ctx.Done()
	cancel()
}

func (s *Session) Handle(method string, f any) func() {
	fv := reflect.ValueOf(f)
	if t := fv.Type(); t.NumIn() != 1 || t.NumOut() != 0 {
		panic(fmt.Sprintf("handler func must be of type func(T): %#v", f))
	}
	h := &Handler{fv, make(chan message, 10)}
	go func() {
		for m := range h.C {
			h.Call(m)
		}
	}()
	s.Lock()
	s.handlers[method] = append(s.handlers[method], h)
	s.Unlock()
	return func() {
		close(h.C)
		s.Lock()
		s.handlers[method] = slices.DeleteFunc(s.handlers[method],
			func(h2 *Handler) bool { return h == h2 })
		s.Unlock()
	}
}

func (s *Session) Await(ctx context.Context, method string, f func() error) error {
	c := make(chan struct{})
	once := sync.OnceFunc(func() { close(c) })
	cancel := s.Handle(method, func(any) { once() })
	defer cancel()
	if err := f(); err != nil {
		return err
	}
	select {
	case <-c:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) Exec(method string, params, v any) error {
	return s.h.exec(s.id, method, params, v)
}

func (s *Session) Visit(url string) error {
	return s.Exec("Page.navigate", Params{"url": url}, nil)
}

func (s *Session) SetDeviceMetrics(width, height int) error {
	return s.Exec("Emulation.setDeviceMetricsOverride", Params{
		"width":             width,
		"height":            height,
		"deviceScaleFactor": map[bool]int{false: 1, true: 2}[width < height],
		"mobile":            width < height,
	}, nil)
}

func (s *Session) Open(html string) error {
	return s.Exec("Page.setDocumentContent", Params{"html": html, "frameId": s.targetID}, nil)
}

func (s *Session) Eval(ctx context.Context, js string, v any) error {
	return s.eval(ctx, js, int(s.contextID.Load()), v)
}

func (s *Session) EvalWait(ctx context.Context, js string, interval time.Duration) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		v := *new(any)
		err := s.Eval(ctx, js, &v)
		if err == nil && v != nil && !reflect.ValueOf(v).IsZero() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(cmp.Or(interval, 100*time.Millisecond)):
		}
	}
}

func (s *Session) eval(ctx context.Context, js string, id int, v any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := make(chan error, 1)
	go func() {
		r, params := struct {
			Result struct{ Value json.RawMessage }
		}{}, Params{"expression": js, "returnByValue": true, "replMode": true, "awaitPromise": true}
		if id != 0 {
			params["contextId"] = id
		}
		dl, ok := ctx.Deadline()
		if ok {
			params["timeout"] = max(1, int((time.Until(dl)+time.Millisecond-1)/time.Millisecond))
		}
		if err := s.Exec("Runtime.evaluate", params, &r); err != nil {
			c <- err
			return
		}
		if v == nil || r.Result.Value == nil || string(r.Result.Value) == "null" {
			c <- nil
			return
		}
		c <- json.Unmarshal(r.Result.Value, v)
	}()
	select {
	case err := <-c:
		return err
	case <-ctx.Done():
		go s.Exec("Runtime.terminateExecution", nil, nil)
		return ctx.Err()
	}
}

func (s *Session) EvalTempUA(js string, v any) error {
	r := struct{ ExecutionContextId int }{}
	params := Params{"frameId": s.targetID, "worldName": s.targetID, "grantUniveralAccess": true}
	if err := s.Exec("Page.createIsolatedWorld", params, &r); err != nil {
		return err
	}
	return s.eval(context.Background(), js, r.ExecutionContextId, v)
}

func (s *Session) EvalUA(js string, v any) error {
	if s.uaContextID == 0 {
		r := struct{ ExecutionContextId int }{}
		params := Params{"frameId": s.targetID, "worldName": s.targetID, "grantUniveralAccess": true}
		if err := s.Exec("Page.createIsolatedWorld", params, &r); err != nil {
			return err
		}
		s.uaContextID = r.ExecutionContextId
	}
	return s.eval(context.Background(), js, s.uaContextID, v)
}

func (s *Session) CaptureSnapshot(ctx context.Context, url string, width, height int) (v string, err error) {
	if err := s.SetDeviceMetrics(width, height); err != nil {
		return "", err
	}
	if err := s.Exec("Page.setLifecycleEventsEnabled", Params{"enabled": true}, nil); err != nil {
		return "", err
	} else if err := s.Await(ctx, "Page.loadEventFired", func() error { return s.Visit(url) }); err != nil {
		return "", err
	}
	return v, s.Eval(ctx, SnapshotJS+"()", &v)
}

func (s *Session) Close() error {
	return s.h.Close(s)
}

func (s *Session) Bind(name string, f any) {
	if err := s.bind(name, int(s.contextID.Load()), f); err != nil {
		panic(err)
	}
}

func (s *Session) BindUA(name string, f any) {
	if s.uaContextID == 0 {
		r := struct{ ExecutionContextId int }{}
		params := Params{"frameId": s.targetID, "worldName": s.targetID, "grantUniveralAccess": true}
		if err := s.Exec("Page.createIsolatedWorld", params, &r); err != nil {
			panic(err)
		}
		s.uaContextID = r.ExecutionContextId
	}
	if err := s.bind(name, s.uaContextID, f); err != nil {
		panic(err)
	}
}

func (s *Session) bind(name string, contextId int, f any) error {
	fv := reflect.ValueOf(f)
	ft := fv.Type()
	s.Lock()
	s.bindings[name] = fv
	s.Unlock()
	params := Params{"name": name}
	if contextId != 0 {
		params["executionContextId"] = contextId
	}
	if err := s.Exec("Runtime.addBinding", params, nil); err != nil {
		return err
	}
	js := fmt.Sprintf(`(() => {
      const binding = window["%[1]s"];
      window.%[1]s = (...args) => new Promise((resolve, reject) => {
        const id = String(window.%[1]s.nextID++);
        window.%[1]s.pending[id] = {resolve, reject};
        binding(JSON.stringify({id, args}));
      });
      Object.assign(window.%[1]s, {pending: {}, nextID: 0});
    })()`, name)
	if isVoid := ft.NumOut() == 0; isVoid {
		js = fmt.Sprintf(`(() => {
          const binding = window["%[1]s"];
          window.%[1]s = (...args) => binding(JSON.stringify({args}));
        })()`, name)
	}
	if err := s.Exec("Page.addScriptToEvaluateOnNewDocument", Params{"source": js}, nil); err != nil {
		return err
	}
	return s.eval(context.Background(), js, contextId, nil)
}

func (s *Session) onBindingCalled(m struct{ Name, Payload string }) {
	s.Lock()
	fv, ok := s.bindings[m.Name]
	s.Unlock()
	if !ok {
		return
	}
	p := struct {
		ID   string
		Args []json.RawMessage
	}{}
	if err := json.Unmarshal([]byte(m.Payload), &p); err != nil {
		panic(err)
	}
	isVoid, isErr, arg := fv.Type().NumOut() == 0, "false", "null"
	if v, err := callBoundFunc(fv, p.Args); isVoid && err == nil {
		return
	} else if isVoid && err != nil {
		s.Err <- fmt.Errorf("%s %s - %s", m.Name, m.Payload, err)
		return
	} else if err != nil {
		isErr, arg = "true", fmt.Sprintf(`new Error("%s")`, err.Error())
	} else if vbs, err := json.Marshal(v); err != nil {
		isErr, arg = "true", fmt.Sprintf(`new Error("marshal: %s")`, err.Error())
	} else {
		isErr, arg = "false", string(vbs)
	}
	js := fmt.Sprintf(`(() => {
      const id = "%[2]s", isErr = %[3]s, arg = %[4]s;
      window.%[1]s.pending[id][isErr ? "reject" : "resolve"](arg);
      delete window.%[1]s.pending[id];
    })()`, m.Name, p.ID, isErr, arg)
	if err := s.Eval(context.Background(), js, nil); err != nil {
		panic(err)
	}
}

func callBoundFunc(fv reflect.Value, args []json.RawMessage) (any, error) {
	ft, avs := fv.Type(), []reflect.Value{}
	numIn, isVariadic := ft.NumIn(), fv.Type().IsVariadic()
	if !isVariadic && len(args) != ft.NumIn() {
		return nil, fmt.Errorf("wrong number of arguments: %d but expected %d", len(args), ft.NumIn())
	}
	for i := 0; i < len(args); i++ {
		var av reflect.Value
		if isVarArg := i >= numIn-1 && isVariadic; isVarArg {
			av = reflect.New(ft.In(ft.NumIn() - 1).Elem())
		} else {
			av = reflect.New(ft.In(i))
		}
		if err := json.Unmarshal(args[i], av.Interface()); err != nil {
			return nil, err
		}
		avs = append(avs, av.Elem())
	}

	rvs := fv.Call(avs)
	if len(rvs) == 0 {
		return nil, nil
	} else if len(rvs) == 1 {
		if err, ok := rvs[0].Interface().(error); ok {
			return nil, err
		}
		return rvs[0].Interface(), nil
	} else if err := rvs[1].Interface(); err != nil {
		return nil, err.(error)
	}
	return rvs[0].Interface(), nil
}

func (h *Handler) Call(m message) {
	av := reflect.New(h.Type().In(0))
	if err := json.Unmarshal(m.Params, av.Interface()); err != nil {
		panic(fmt.Errorf("could not marshal %s into %T", string(m.Params), av.Interface()))
	}
	h.Value.Call([]reflect.Value{av.Elem()})
}
