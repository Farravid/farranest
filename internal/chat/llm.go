// Package chat is the in-panel AI chat (ARCHITECTURE.md, «Fase 6: Chat con
// IA»). It uses the MCP tools with the permissions of the person chatting:
// read-only tools run at once, anything that changes something becomes a
// confirmation card that only the person can accept.
package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/farravid/farranest/internal/perfiles"
)

// ToolCall is one tool the model asked for.
type ToolCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

// Msg is one message of the conversation as the model sees it.
type Msg struct {
	Role  string // user | assistant | tool
	Text  string
	Calls []ToolCall // assistant
	// Tool results.
	CallID string
	Name   string
	// Tokens the server says this answer took (0: it didn't say).
	InTokens, OutTokens int
}

type ToolDef struct {
	Name, Description string
	Schema            map[string]any
}

type Request struct {
	System    string
	Messages  []Msg
	Tools     []ToolDef
	MaxTokens int
}

// Provider streams one model answer: text goes to onText as it arrives and
// the whole message (text and tool calls) is returned at the end.
type Provider interface {
	Stream(ctx context.Context, req Request, onText func(string)) (Msg, error)
}

// Config is the AI endpoint the person configured.
type Config struct {
	Provider string // openai | anthropic | claude-code
	BaseURL  string
	Model    string
	Key      string
	// Usage asks an OpenAI-compatible server to report the tokens of a
	// streamed answer (stream_options); for the agents' budget on paid
	// servers. Anthropic always reports them.
	Usage bool
}

// NewProvider returns the client for cfg.Provider.
func NewProvider(cfg Config, c *http.Client) Provider {
	switch cfg.Provider {
	case "anthropic":
		return &anthropic{cfg, c}
	case perfiles.ClaudeCode:
		return &claudeCode{cfg, c}
	}
	return &openAI{cfg, c}
}

func maxTokens(r Request) int {
	if r.MaxTokens > 0 {
		return r.MaxTokens
	}
	return 1500
}

func postStream(ctx context.Context, c *http.Client, url string, headers map[string]string, body any) (*http.Response, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		return nil, fmt.Errorf("la IA respondió HTTP %d: %s", resp.StatusCode, snippet)
	}
	return resp, nil
}

// sseData calls fn with the payload of every `data:` line.
func sseData(r io.Reader, fn func(data []byte) (stop bool, err error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if len(data) == 0 {
			continue
		}
		stop, err := fn(data)
		if err != nil || stop {
			return err
		}
	}
	return sc.Err()
}

// --- OpenAI-compatible (Ollama, llama.cpp, vLLM, OpenRouter…) ---

type openAI struct {
	cfg Config
	c   *http.Client
}

func (o *openAI) messages(r Request) []map[string]any {
	out := []map[string]any{{"role": "system", "content": r.System}}
	for _, m := range r.Messages {
		switch m.Role {
		case "user":
			out = append(out, map[string]any{"role": "user", "content": m.Text})
		case "assistant":
			if m.Text == "" && len(m.Calls) == 0 {
				continue
			}
			am := map[string]any{"role": "assistant", "content": m.Text}
			if len(m.Calls) > 0 {
				var calls []map[string]any
				for _, c := range m.Calls {
					args := string(c.Args)
					if args == "" {
						args = "{}"
					}
					calls = append(calls, map[string]any{"id": c.ID, "type": "function",
						"function": map[string]any{"name": c.Name, "arguments": args}})
				}
				am["tool_calls"] = calls
			}
			out = append(out, am)
		case "tool":
			out = append(out, map[string]any{"role": "tool", "tool_call_id": m.CallID, "content": m.Text})
		}
	}
	return out
}

func (o *openAI) Stream(ctx context.Context, r Request, onText func(string)) (Msg, error) {
	base := strings.TrimRight(o.cfg.BaseURL, "/")
	if base == "" {
		return Msg{}, errors.New("falta la dirección base de la IA")
	}
	body := map[string]any{"model": o.cfg.Model, "stream": true, "max_tokens": maxTokens(r), "temperature": 0.2, "messages": o.messages(r)}
	if o.cfg.Usage {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if len(r.Tools) > 0 {
		var tools []map[string]any
		for _, t := range r.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Schema}})
		}
		body["tools"] = tools
	}
	h := map[string]string{}
	if o.cfg.Key != "" {
		h["Authorization"] = "Bearer " + o.cfg.Key
	}
	resp, err := postStream(ctx, o.c, base+"/chat/completions", h, body)
	if err != nil {
		return Msg{}, err
	}
	defer resp.Body.Close()
	return parseOpenAI(resp.Body, onText)
}

type oaCall struct {
	id, name string
	args     strings.Builder
}

func parseOpenAI(r io.Reader, onText func(string)) (Msg, error) {
	out := Msg{Role: "assistant"}
	var text strings.Builder
	var calls []*oaCall
	err := sseData(r, func(data []byte) (bool, error) {
		if string(data) == "[DONE]" {
			return true, nil
		}
		var ev struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Usage *struct {
				Prompt     int `json:"prompt_tokens"`
				Completion int `json:"completion_tokens"`
			} `json:"usage"`
			Choices []struct {
				Delta struct {
					Content   *string `json:"content"`
					ToolCalls []struct {
						Index    *int   `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string          `json:"name"`
							Arguments json.RawMessage `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return false, nil // a line we don't understand
		}
		if ev.Error != nil {
			return true, errors.New("la IA devolvió un error: " + ev.Error.Message)
		}
		if ev.Usage != nil {
			out.InTokens, out.OutTokens = ev.Usage.Prompt, ev.Usage.Completion
		}
		for _, ch := range ev.Choices {
			if c := ch.Delta.Content; c != nil && *c != "" {
				text.WriteString(*c)
				if onText != nil {
					onText(*c)
				}
			}
			for i, tc := range ch.Delta.ToolCalls {
				idx := i
				if tc.Index != nil {
					idx = *tc.Index
				}
				for len(calls) <= idx {
					calls = append(calls, &oaCall{})
				}
				c := calls[idx]
				if tc.ID != "" {
					c.id = tc.ID
				}
				if tc.Function.Name != "" {
					c.name = tc.Function.Name
				}
				// Arguments are a JSON string in pieces; some servers send an object.
				if a := tc.Function.Arguments; len(a) > 0 {
					var s string
					if json.Unmarshal(a, &s) == nil {
						c.args.WriteString(s)
					} else {
						c.args.Write(a)
					}
				}
			}
		}
		return false, nil
	})
	if err != nil {
		return out, err
	}
	out.Text = text.String()
	for i, c := range calls {
		if c.name == "" {
			continue
		}
		id := c.id
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		out.Calls = append(out.Calls, ToolCall{ID: id, Name: c.name, Args: json.RawMessage(c.args.String())})
	}
	return out, nil
}

// --- Anthropic Messages API ---

type anthropic struct {
	cfg Config
	c   *http.Client
}

type aMsg struct {
	Role    string           `json:"role"`
	Content []map[string]any `json:"content"`
}

func anthropicMessages(msgs []Msg) []aMsg {
	var out []aMsg
	add := func(role string, blocks ...map[string]any) {
		if len(blocks) == 0 {
			return
		}
		// Roles must alternate: tool results and a following question go in one user turn.
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, aMsg{Role: role, Content: blocks})
	}
	for _, m := range msgs {
		switch m.Role {
		case "user":
			add("user", map[string]any{"type": "text", "text": m.Text})
		case "assistant":
			var blocks []map[string]any
			if m.Text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Text})
			}
			for _, c := range m.Calls {
				var input any = map[string]any{}
				if len(c.Args) > 0 {
					var v map[string]any
					if json.Unmarshal(c.Args, &v) == nil && v != nil {
						input = v
					}
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": input})
			}
			add("assistant", blocks...)
		case "tool":
			add("user", map[string]any{"type": "tool_result", "tool_use_id": m.CallID, "content": m.Text})
		}
	}
	return out
}

func (a *anthropic) Stream(ctx context.Context, r Request, onText func(string)) (Msg, error) {
	base := strings.TrimRight(a.cfg.BaseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	base = strings.TrimSuffix(base, "/v1")
	body := map[string]any{"model": a.cfg.Model, "max_tokens": maxTokens(r), "stream": true, "system": r.System, "messages": anthropicMessages(r.Messages)}
	if len(r.Tools) > 0 {
		var tools []map[string]any
		for _, t := range r.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": t.Schema})
		}
		body["tools"] = tools
	}
	resp, err := postStream(ctx, a.c, base+"/v1/messages", map[string]string{"x-api-key": a.cfg.Key, "anthropic-version": "2023-06-01"}, body)
	if err != nil {
		return Msg{}, err
	}
	defer resp.Body.Close()
	return parseAnthropic(resp.Body, onText)
}

func parseAnthropic(r io.Reader, onText func(string)) (Msg, error) {
	s := &anthropicStream{onText: onText}
	err := sseData(r, s.event)
	return s.msg(), err
}

// anthropicStream builds one answer from the Messages API's stream events;
// Claude Code's stream_event lines carry the same events.
type anthropicStream struct {
	onText func(string)
	m      Msg
	text   strings.Builder
	blocks map[int]*aBlock
	order  []int
}

type aBlock struct {
	kind, id, name string
	args           strings.Builder
}

func (s *anthropicStream) write(t string) {
	s.text.WriteString(t)
	if s.onText != nil {
		s.onText(t)
	}
}

func (s *anthropicStream) msg() Msg {
	out := s.m
	out.Role, out.Text = "assistant", s.text.String()
	for _, i := range s.order {
		if b := s.blocks[i]; b.kind == "tool_use" {
			out.Calls = append(out.Calls, ToolCall{ID: b.id, Name: b.name, Args: json.RawMessage(b.args.String())})
		}
	}
	return out
}

func (s *anthropicStream) event(data []byte) (bool, error) {
	out := &s.m
	if s.blocks == nil {
		s.blocks = map[int]*aBlock{}
	}
	type usage struct {
		In  int `json:"input_tokens"`
		Out int `json:"output_tokens"`
	}
	var ev struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			Usage usage `json:"usage"`
		} `json:"message"`
		Usage        usage `json:"usage"`
		ContentBlock struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
			Text string `json:"text"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			PartialJSON string `json:"partial_json"`
		} `json:"delta"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &ev); err != nil {
		return false, nil
	}
	switch ev.Type {
	case "message_start":
		out.InTokens, out.OutTokens = ev.Message.Usage.In, ev.Message.Usage.Out
	case "message_delta":
		if ev.Usage.Out > 0 {
			out.OutTokens = ev.Usage.Out
		}
	case "content_block_start":
		b := &aBlock{kind: ev.ContentBlock.Type, id: ev.ContentBlock.ID, name: ev.ContentBlock.Name}
		s.blocks[ev.Index] = b
		s.order = append(s.order, ev.Index)
		if b.kind == "text" && ev.ContentBlock.Text != "" {
			s.write(ev.ContentBlock.Text)
		}
	case "content_block_delta":
		b := s.blocks[ev.Index]
		switch ev.Delta.Type {
		case "text_delta":
			s.write(ev.Delta.Text)
		case "input_json_delta":
			if b != nil {
				b.args.WriteString(ev.Delta.PartialJSON)
			}
		}
	case "message_stop":
		return true, nil
	case "error":
		return true, errors.New("la IA devolvió un error: " + ev.Error.Message)
	}
	return false, nil
}
