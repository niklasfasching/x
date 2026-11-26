package ai

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"time"
)

type Chat struct {
	Messages []Message
	Tools    []Tool
	ChatMeta
}

type ChatMeta struct {
	ID                          string
	Title                       string
	Model                       string
	System                      string
	LoopCount, CompactTailTurns int
	ElideBefore                 int
	CreatedAt, UpdatedAt        time.Time
}

var Models = map[string]Client{}

type API struct {
	URL, Key, Model, Type string
	DisplayLabel          string
	MaxTokens             int
	Temperature           float64
	Timeout               time.Duration
	HTTPClient            *http.Client
	Vision                bool
	ReasoningField        string
}

func (c *API) Name() string  { return c.Model }
func (c *API) Label() string { return c.DisplayLabel }

type Message struct {
	Role     string        `json:"role"`
	Content  []Block       `json:"content"`
	Time     time.Time     `json:"_time,omitzero"`
	Usage    Usage         `json:"_usage,omitzero"`
	Duration time.Duration `json:"_duration,omitzero"`
}

type Block struct {
	Type      string        `json:"type"`
	Text      string        `json:"text,omitempty"`
	ID        string        `json:"id,omitempty"`
	Name      string        `json:"name,omitempty"`
	Input     RawJSON       `json:"input,omitempty"`
	ToolUseID string        `json:"tool_use_id,omitempty"`
	Content   string        `json:"content,omitempty"`
	IsError   bool          `json:"is_error,omitempty"`
	Source    *ImageSource  `json:"source,omitempty"`
	Src       template.URL  `json:"_src,omitempty"`
	Summary   string        `json:"_summary,omitempty"`
	Details   string        `json:"_details,omitempty"`
	HTML      template.HTML `json:"_html,omitempty"`
	Caption   string        `json:"_caption,omitempty"`
}

type ImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Schema      jsontext.Value `json:"input_schema"`
	Handler     Handler        `json:"-"`
}

type Usage struct {
	InputTokens              int    `json:"input_tokens"`
	OutputTokens             int    `json:"output_tokens"`
	CacheCreationInputTokens int    `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int    `json:"cache_read_input_tokens"`
	StopReason               string `json:"stop_reason,omitempty"`
}

func (ch *Chat) Usage() Usage {
	u := Usage{}
	for _, m := range ch.Messages {
		u = u.Add(m.Usage)
	}
	return u
}

func (a Usage) Add(b Usage) Usage {
	return Usage{
		InputTokens:              a.InputTokens + b.InputTokens,
		OutputTokens:             a.OutputTokens + b.OutputTokens,
		CacheCreationInputTokens: a.CacheCreationInputTokens + b.CacheCreationInputTokens,
		CacheReadInputTokens:     a.CacheReadInputTokens + b.CacheReadInputTokens,
		StopReason:               b.StopReason,
	}
}

type Handler func(context.Context, Block) Block
type Client interface {
	Send(context.Context, *Chat) ([]Block, Usage, error)
	Name() string
	Label() string
}

func NewChat(model, system string, tools []Tool, msgs ...Message) *Chat {
	return &Chat{ChatMeta: ChatMeta{Model: model, System: system}, Messages: msgs, Tools: tools}
}

func (ch *Chat) Loop(ctx context.Context, f func(Message, int) error, msgs ...Message) error {
	c, ok := Models[ch.Model]
	if !ok {
		return fmt.Errorf("unknown model: %q", ch.Model)
	}
	ctx = context.WithValue(ctx, "ai/chat", ch)
	if err := ch.padTail(f, msgs); err != nil {
		return err
	}
	for _, m := range msgs {
		m.Time = time.Now()
		ch.Messages = append(ch.Messages, m)
		if err := ch.notify(m, f); err != nil {
			return err
		}
	}
	for i := 0; ch.LoopCount <= 0 || i < ch.LoopCount; i++ {
		t0 := time.Now()
		blks, usage, err := c.Send(ctx, ch)
		if errors.Is(err, ErrContextOverflow) && ch.Compact(ch.CompactTailTurns) > 0 {
			if err := f(Message{}, -2); err != nil {
				return err
			}
			continue
		} else if err := errors.Join(err, ctx.Err()); err != nil {
			m := Message{Role: "assistant", Time: time.Now(),
				Content: []Block{{Type: "text", Text: err.Error()}}}
			ch.Messages = append(ch.Messages, m)
			return errors.Join(ch.notify(m, f), err)
		}
		m, errs := Message{
			Role: "assistant", Content: blks, Time: time.Now(),
			Usage: usage, Duration: time.Since(t0),
		}, []error{}
		ch.Messages = append(ch.Messages, m)
		if err := ch.notify(m, f); err != nil {
			return err
		}
		ch.Messages = append(ch.Messages, Message{Role: "user", Time: time.Now()})
		rm := &ch.Messages[len(ch.Messages)-1]
		for _, b := range m.Content {
			if b.Type != "tool_use" {
				continue
			}
			rb := Block{
				Type: "tool_result", ToolUseID: b.ID, IsError: true,
				Content: "tool not found", Summary: "tool not found: " + b.Name,
			}
			for _, t := range ch.Tools {
				if t.Name == b.Name {
					rb = t.Handler(ctx, b)
					break
				}
			}
			rm.Content = append(rm.Content, rb)
			if err := f(*rm, len(rm.Content)-1); err != nil {
				errs = append(errs, err)
			}
		}
		if len(rm.Content) == 0 {
			ch.Messages = ch.Messages[:len(ch.Messages)-1]
			return nil
		} else if err := errors.Join(append(errs, f(*rm, -1))...); err != nil {
			return err
		}
	}
	return fmt.Errorf("loop: exceeded %d iterations", ch.LoopCount)
}

func (ch *Chat) Compact(nTailTurns int) int {
	cutoff, turns := -1, 0
	for i := len(ch.Messages) - 1; i >= 0 && nTailTurns > 0; i-- {
		m := ch.Messages[i]
		if m.Role == "user" && (len(m.Content) == 0 || m.Content[0].Type != "tool_result") {
			if turns++; turns > nTailTurns {
				cutoff = i
				break
			}
		}
	}
	if cutoff <= ch.ElideBefore {
		cutoff = ch.ElideBefore + 1
	}
	if cutoff >= len(ch.Messages) {
		return 0
	}
	advanced := cutoff - ch.ElideBefore
	ch.ElideBefore = cutoff
	return advanced
}

func elideMessages(msgs []Message, before int) []Message {
	if before <= 0 {
		return msgs
	}
	out := slices.Clone(msgs)
	for i := 0; i < before && i < len(out); i++ {
		m := &out[i]
		blks := slices.Clone(m.Content)
		for j := range blks {
			b := &blks[j]
			if b.Type != "tool_result" && m.Role != "assistant" {
				continue
			}
			if b.Text != "" {
				b.Text = "[elided]"
			}
			if b.Content != "" {
				b.Content = "[elided]"
			}
			if b.Details != "" {
				b.Details = "[elided]"
			}
		}
		m.Content = blks
	}
	return out
}

func (ch *Chat) padTail(f func(Message, int) error, incoming []Message) error {
	n := len(ch.Messages)
	if n == 0 {
		return nil
	}
	last, pad := ch.Messages[n-1], Message{Time: time.Now()}
	switch {
	case last.Role == "assistant":
		pad.Role = "user"
		for _, b := range last.Content {
			if b.Type == "tool_use" {
				pad.Content = append(pad.Content, Block{
					Type: "tool_result", ToolUseID: b.ID, IsError: true,
					Content: "interrupted", Summary: "interrupted: " + b.Name,
				})
			}
		}
	case last.Role == "user" && len(incoming) > 0 && incoming[0].Role == "user" &&
		(len(last.Content) == 0 || last.Content[0].Type != "tool_result"):
		pad.Role = "assistant"
		pad.Content = []Block{{Type: "text", Text: "(continued)"}}
	}
	if len(pad.Content) == 0 {
		return nil
	}
	ch.Messages = append(ch.Messages, pad)
	return ch.notify(pad, f)
}

func (ch *Chat) notify(m Message, f func(m Message, i int) error) error {
	for i := range m.Content {
		if err := f(m, i); err != nil {
			return err
		}
	}
	return f(m, -1)
}

func (c *API) Send(ctx context.Context, ch *Chat) ([]Block, Usage, error) {
	switch c.Type {
	case "anthropic":
		return c.SendAnthropic(ctx, ch)
	case "openai":
		return c.SendOpenAI(ctx, ch)
	default:
		return nil, Usage{}, fmt.Errorf("unknown type: %q", c.Type)
	}
}
