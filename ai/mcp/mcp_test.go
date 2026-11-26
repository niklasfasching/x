package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServer(t *testing.T) {
	s := &Server{
		Name: "t", Instructions: "hi",
		Tools: []Tool{
			{Name: "echo", Required: []string{"text"}, Optional: []string{"mode"}, Enums: map[string][]string{"mode": {"a", "b"}}, ReadOnly: true},
			{Name: "fail"},
			{Name: "obj", Required: []string{"o"}, Props: map[string]any{"o": map[string]any{"type": "object"}}},
		},
		Call: func(ctx context.Context, name string, args json.RawMessage) (map[string]any, error) {
			if name == "fail" {
				return nil, errors.New("boom")
			}
			v := struct{ Text string }{}
			err := json.Unmarshal(args, &v)
			return TextResult(v.Text, err)
		},
		Read: func(ctx context.Context, uri string) (map[string]any, error) {
			if uri != "t://a" {
				return nil, errors.New("not found")
			}
			return map[string]any{"contents": []map[string]any{{"uri": uri, "blob": "eA=="}}}, nil
		},
	}
	for _, tc := range []struct {
		name, body, origin string
		status             int
		want               []string
	}{
		{"initialize", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, "", 200, []string{`"protocolVersion":"2025-06-18"`, `"resources":{}`, `"instructions":"hi"`, `"name":"t"`}},
		{"ping", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "", 200, []string{`"result":{}`}},
		{"list", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "", 200, []string{`"required":["text"]`, `"enum":["a","b"]`, `"readOnlyHint":true`, `"required":[]`, `"o":{"type":"object"}`}},
		{"call", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"yo"}}}`, "", 200, []string{`"text":"yo"`}},
		{"tool error", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"fail","arguments":{}}}`, "", 200, []string{`"isError":true`, `"text":"boom"`}},
		{"unknown tool", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nope"}}`, "", 200, []string{`"code":-32602`}},
		{"read", `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"t://a"}}`, "", 200, []string{`"blob":"eA=="`}},
		{"read missing", `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"t://b"}}`, "", 200, []string{`"code":-32002`}},
		{"unknown method", `{"jsonrpc":"2.0","id":1,"method":"nope"}`, "", 200, []string{`"code":-32601`}},
		{"notification", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "", 202, nil},
		{"origin", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "https://evil.example", 403, nil},
	} {
		r := httptest.NewRequest("POST", "/mcp/secret", strings.NewReader(tc.body))
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s: status %d: %s", tc.name, w.Code, w.Body)
		}
		for _, want := range tc.want {
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("%s: missing %q in %s", tc.name, want, w.Body)
			}
		}
	}
}
