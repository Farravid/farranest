package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

type anthropic struct {
	cfg Conn
	c   *http.Client
	thinker
	options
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
			var blocks []map[string]any
			for _, im := range m.Images {
				blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{
					"type": "base64", "media_type": im.Mime, "data": base64.StdEncoding.EncodeToString(im.Data)}})
			}
			add("user", append(blocks, map[string]any{"type": "text", "text": m.Text})...)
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
	return a.thinker.ask(r, func(r Request) (Msg, error) {
		return a.options.ask(r, func(r Request) (Msg, error) { return a.send(ctx, r, onText) })
	})
}

func (a *anthropic) send(ctx context.Context, r Request, onText func(string)) (Msg, error) {
	base := strings.TrimRight(a.cfg.BaseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	base = strings.TrimSuffix(base, "/v1")
	body := map[string]any{"model": a.cfg.Model, "max_tokens": maxTokens(r), "stream": true, "system": r.System, "messages": anthropicMessages(r.Messages)}
	if r.Temperature != nil {
		body["temperature"] = *r.Temperature
	}
	conf := map[string]any{}
	if r.Schema != nil {
		conf["format"] = map[string]any{"type": "json_schema", "schema": r.Schema}
	}
	switch r.Reasoning {
	case "":
	case ReasoningOff:
		conf["effort"] = "low"
	default:
		conf["effort"] = r.Reasoning
		if r.Reasoning == ReasoningHigh {
			body["thinking"] = map[string]any{"type": "adaptive"}
		}
	}
	if len(conf) > 0 {
		body["output_config"] = conf
	}
	if len(r.Tools) > 0 {
		var tools []map[string]any
		for _, t := range r.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": t.Schema})
		}
		body["tools"] = tools
	}
	resp, err := postStream(ctx, a.c, base+"/v1/messages", map[string]string{"x-api-key": a.cfg.Key, "anthropic-version": "2023-06-01"}, body)
	if err != nil {
		return Msg{}, refusal(err, r)
	}
	defer resp.Body.Close()
	return parseAnthropic(resp.Body, onText)
}

func parseAnthropic(r io.Reader, onText func(string)) (Msg, error) {
	s := &anthropicStream{onText: onText}
	ended := false
	err := sseData(r, func(data []byte) (stop bool, err error) {
		stop, err = s.event(data)
		ended = ended || stop
		return stop, err
	})
	if err == nil && !ended {
		err = io.ErrUnexpectedEOF
	}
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
			StopReason  string `json:"stop_reason"`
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
		if ev.Delta.StopReason == "max_tokens" {
			out.CutShort = true
		}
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
		return true, streamError(ev.Error.Message)
	}
	return false, nil
}
