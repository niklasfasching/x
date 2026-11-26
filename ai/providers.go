package ai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"
)

type OAIMessage struct {
	Role             string        `json:"role"`
	Content          any           `json:"content"`
	ReasoningContent string        `json:"reasoning_content,omitempty"`
	ToolCallID       string        `json:"tool_call_id,omitempty"`
	Name             string        `json:"name,omitempty"`
	Reasoning        string        `json:"reasoning,omitempty"`
	ToolCalls        []OAIToolCall `json:"tool_calls,omitempty"`
}

type OAIToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type OAITool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description,omitempty"`
		Parameters  jsontext.Value `json:"parameters,omitempty"`
	} `json:"function"`
}

type OAIContentPart struct {
	Type     string       `json:"type"`
	Text     string       `json:"text,omitempty"`
	ImageURL *OAIImageURL `json:"image_url,omitempty"`
}

type OAIImageURL struct {
	URL string `json:"url"`
}

var Marshallers = json.WithMarshalers(json.MarshalFunc(func(m Message) ([]byte, error) {
	m.Time, m.Usage, m.Duration = time.Time{}, Usage{}, 0 // NOTE: hide internal fields from API
	return json.Marshal(m, json.WithMarshalers(json.MarshalFunc(func(b Block) ([]byte, error) {
		b.Src, b.Summary, b.Details, b.Caption = "", "", "", "" // NOTE: hide internal fields from API
		return json.Marshal(b)
	})))
}))

func (c *API) SendAnthropic(ctx context.Context, ch *Chat) ([]Block, Usage, error) {
	body, err := json.Marshal(map[string]any{
		"model":       c.Model,
		"max_tokens":  cmp.Or(c.MaxTokens, 4096),
		"system":      ch.System,
		"messages":    stripImages(elideMessages(ch.Messages, ch.ElideBefore), c.Vision),
		"tools":       ch.Tools,
		"temperature": cmp.Or(c.Temperature, 0.2),
	}, Marshallers)
	if err != nil {
		return nil, Usage{}, fmt.Errorf("marshal: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.Timeout, 10*time.Minute))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, Usage{}, fmt.Errorf("req: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", c.Key)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, Usage{}, fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()
	bs, err := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		if isContextOverflow(resp.StatusCode, string(bs)) {
			return nil, Usage{}, fmt.Errorf("%w: %s", ErrContextOverflow, string(bs))
		}
		return nil, Usage{}, fmt.Errorf("http %d: %s", resp.StatusCode, string(bs))
	}
	r := struct {
		Content    []Block `json:"content"`
		Usage      Usage   `json:"usage"`
		StopReason string  `json:"stop_reason"`
	}{}
	if err := json.Unmarshal(bs, &r); err != nil {
		return nil, Usage{}, fmt.Errorf("parse: %w", err)
	}
	r.Usage.StopReason = r.StopReason
	return r.Content, r.Usage, nil
}

func (c *API) SendOpenAI(ctx context.Context, ch *Chat) ([]Block, Usage, error) {
	msgs := []OAIMessage{}
	if ch.System != "" {
		msgs = append(msgs, OAIMessage{Role: "system", Content: ch.System})
	}
	for _, m := range elideMessages(ch.Messages, ch.ElideBefore) {
		km, parts, text := OAIMessage{Role: m.Role}, []OAIContentPart{}, ""
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				if c.Vision && m.Role == "user" {
					parts = append(parts, OAIContentPart{Type: "text", Text: b.Text})
				} else {
					text += b.Text
				}
			case "image":
				if c.Vision && m.Role == "user" {
					parts = append(parts, OAIContentPart{
						Type:     "image_url",
						ImageURL: &OAIImageURL{"data:" + b.Source.MediaType + ";base64," + b.Source.Data},
					})
				} else {
					text += "[" + b.Caption + "]"
				}
			case "reasoning":
				switch c.ReasoningField {
				case "reasoning_content":
					km.ReasoningContent += b.Text
				case "reasoning":
					km.Reasoning += b.Text
				}
			case "tool_use":
				km.ToolCalls = append(km.ToolCalls, OAIToolCall{
					ID: b.ID, Type: "function",
					Function: struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					}{b.Name, cmp.Or(string(b.Input), "{}")},
				})
			case "tool_result":
				msgs = append(msgs, OAIMessage{
					Role: "tool", ToolCallID: b.ToolUseID, Content: b.Content,
				})
			}
		}
		if len(parts) != 0 {
			km.Content = parts
		} else if text != "" || len(km.ToolCalls) != 0 {
			km.Content = text
		}
		if km.Content != nil || km.ReasoningContent != "" || km.Reasoning != "" || len(km.ToolCalls) > 0 {
			msgs = append(msgs, km)
		}
	}
	tools := make([]OAITool, len(ch.Tools))
	for i, t := range ch.Tools {
		tools[i].Type = "function"
		tools[i].Function.Name = t.Name
		tools[i].Function.Description = t.Description
		tools[i].Function.Parameters = jsontext.Value(
			cmp.Or(string(t.Schema), `{"type":"object","properties":{}}`))
	}
	body := map[string]any{
		"model":       c.Model,
		"max_tokens":  cmp.Or(c.MaxTokens, 4096),
		"messages":    msgs,
		"temperature": cmp.Or(c.Temperature, 0.2),
		"stream":      false,
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	bs, err := json.Marshal(body, Marshallers)
	if err != nil {
		return nil, Usage{}, fmt.Errorf("marshal: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.Timeout, 10*time.Minute))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL, bytes.NewReader(bs))
	if err != nil {
		return nil, Usage{}, fmt.Errorf("req: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Key)
	hc := c.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, Usage{}, fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()
	bs, err = io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		if isContextOverflow(resp.StatusCode, string(bs)) {
			return nil, Usage{}, fmt.Errorf("%w: %s", ErrContextOverflow, string(bs))
		}
		return nil, Usage{}, fmt.Errorf("http %d: %s", resp.StatusCode, string(bs))
	}
	r := struct {
		Choices []struct {
			Message      OAIMessage `json:"message"`
			FinishReason string     `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens       int `json:"prompt_tokens"`
			CompletionTokens   int `json:"completion_tokens"`
			PromptTokenDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}{}
	if err := json.Unmarshal(bs, &r); err != nil {
		return nil, Usage{}, fmt.Errorf("parse: %w", err)
	}
	if len(r.Choices) == 0 {
		return nil, Usage{}, fmt.Errorf("parse: missing choices")
	}
	m := r.Choices[0].Message
	blks := []Block{}
	if rc := cmp.Or(m.ReasoningContent, m.Reasoning); rc != "" {
		blks = append(blks, Block{Type: "reasoning", Text: rc})
	}
	if txt, ok := m.Content.(string); ok {
		blks = append(blks, Block{Type: "text", Text: txt})
	}
	for _, tc := range m.ToolCalls {
		blks = append(blks, Block{
			Type: "tool_use", ID: tc.ID, Name: tc.Function.Name,
			Input: RawJSON(tc.Function.Arguments),
		})
	}
	return blks, Usage{
		InputTokens:          r.Usage.PromptTokens - r.Usage.PromptTokenDetails.CachedTokens,
		OutputTokens:         r.Usage.CompletionTokens,
		CacheReadInputTokens: r.Usage.PromptTokenDetails.CachedTokens,
		StopReason:           r.Choices[0].FinishReason,
	}, nil
}

func stripImages(msgs []Message, vision bool) []Message {
	if vision {
		return msgs
	}
	out := slices.Clone(msgs)
	for i, m := range out {
		blks := slices.Clone(m.Content)
		for j, b := range blks {
			if b.Type == "image" {
				blks[j] = Block{Type: "text", Text: "[" + b.Caption + "]"}
			}
		}
		out[i].Content = blks
	}
	return out
}
