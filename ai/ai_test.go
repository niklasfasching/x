package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/niklasfasching/x/snap"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAPIAnthropicSend(t *testing.T) {
	c := &API{
		URL:   "http://example.test/messages",
		Key:   "test-key",
		Model: "test-model",
		Type:  "anthropic",

		HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if got := r.Header.Get("X-Api-Key"); got != "test-key" {
				t.Fatalf("X-Api-Key=%q", got)
			}
			if got := r.Header.Get("Anthropic-Version"); got != "2023-06-01" {
				t.Fatalf("Anthropic-Version=%q", got)
			}
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(`{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":123,"output_tokens":45}}`)),
				Header:     http.Header{},
			}, nil
		})},
	}
	blks, usage, err := c.Send(context.Background(), &Chat{
		ChatMeta: ChatMeta{System: "system"},
		Messages: []Message{Msg("user", "hello")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := usage, (Usage{InputTokens: 123, OutputTokens: 45}); got != want {
		t.Fatalf("usage=%+v want=%+v", got, want)
	}
	if len(blks) != 1 || blks[0].Text != "ok" {
		t.Fatalf("blocks=%+v", blks)
	}
}

func TestCoreToolGeneratedDocs(t *testing.T) {
	vfs := FS{"app": RWDir(t.TempDir())}
	tools := []Tool{
		EditTool(vfs),
		DeleteTool(vfs),
		CopyTool(vfs),
		MoveTool(vfs),
		SaveImageTool(vfs),
		GlobTool(fstest.MapFS{}),
		ReadTool(fstest.MapFS{}),
		GrepTool(fstest.MapFS{}),
		FetchTool(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), vfs),
		SearchTool(),
		GenerateAssetTool(vfs, "app", "files/", "", "", "", ""),
	}
	type toolDoc struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Schema      json.RawMessage `json:"input_schema"`
	}
	docs := make([]toolDoc, len(tools))
	for i, tool := range tools {
		docs[i] = toolDoc{
			Name:        tool.Name,
			Description: tool.Description,
			Schema:      json.RawMessage(tool.Schema),
		}
	}
	snap.NamedSnap(t, "core_tool_schemas.json", docs)
}
