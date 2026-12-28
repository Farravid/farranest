package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type openAI struct {
	cfg Conn
	c   *http.Client
	thinker
	options
}

func (o *openAI) messages(r Request) []map[string]any {
	out := []map[string]any{{"role": "system", "content": r.System}}
	for _, m := range r.Messages {
		switch m.Role {
		case "user":
			out = append(out, map[string]any{"role": "user", "content": openAIContent(m)})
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

// openAIContent is a plain string without images: some local servers
// don't take the array of parts.
func openAIContent(m Msg) any {
	if len(m.Images) == 0 {
		return m.Text
	}
	var parts []map[string]any
	for _, im := range m.Images {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{
			"url": "data:" + im.Mime + ";base64," + base64.StdEncoding.EncodeToString(im.Data)}})
	}
	return append(parts, map[string]any{"type": "text", "text": m.Text})
}

func (o *openAI) Stream(ctx context.Context, r Request, onText func(string)) (Msg, error) {
	return o.thinker.ask(r, func(r Request) (Msg, error) {
		return o.options.ask(r, func(r Request) (Msg, error) { return o.send(ctx, r, onText) })
	})
}

func (o *openAI) send(ctx context.Context, r Request, onText func(string)) (Msg, error) {
	base := strings.TrimRight(o.cfg.BaseURL, "/")
	if base == "" {
		return Msg{}, errors.New("The AI base address is missing")
	}
	temp := 0.2
	if r.Temperature != nil {
		temp = *r.Temperature
	}
	body := map[string]any{"model": o.cfg.Model, "stream": true, "max_tokens": maxTokens(r), "temperature": temp, "messages": o.messages(r)}
	if o.cfg.Usage && !r.noUsage {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	switch r.Reasoning {
	case "":
	case ReasoningOff:
		body["reasoning_effort"], body["thinking_budget_tokens"] = "none", 0
	default:
		body["reasoning_effort"] = r.Reasoning
	}
	if r.Schema != nil {
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "answer", "strict": true, "schema": r.Schema}}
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
		return Msg{}, refusal(err, r)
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
	ended := false // by [DONE] or a finish_reason: some servers send only one
	err := sseData(r, func(data []byte) (bool, error) {
		if string(data) == "[DONE]" {
			ended = true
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
				Finish json.RawMessage `json:"finish_reason"` // a string, but a server may differ
			} `json:"choices"`
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return false, nil // a line we don't understand
		}
		if ev.Error != nil {
			return true, streamError(ev.Error.Message)
		}
		if ev.Usage != nil {
			out.InTokens, out.OutTokens = ev.Usage.Prompt, ev.Usage.Completion
		}
		for _, ch := range ev.Choices {
			if f := string(ch.Finish); f != "" && f != "null" && f != `""` {
				ended = true
			}
			if string(ch.Finish) == `"length"` {
				out.CutShort = true
			}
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
	if err == nil && !ended {
		err = io.ErrUnexpectedEOF
	}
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
