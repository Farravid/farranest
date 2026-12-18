// Package llm is Farranest's one client for a language model: an
// OpenAI-compatible server (Ollama, llama.cpp, vLLM, OpenRouter…),
// Anthropic's API, or the Claude Code CLI the person installed. The chat,
// the agents and the update assessor all go through Provider.
//
// A new engine is one more file here and one more value of Conn.Provider;
// nothing outside the package changes.
package llm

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
	// Temperature fixes the sampling (nil: the adapter's default). The
	// Claude Code CLI has no way to set it.
	Temperature *float64
}

// Zero is temperature 0: the same question gets the same answer.
func Zero() *float64 { z := 0.0; return &z }

// Provider streams one model answer: text goes to onText as it arrives and
// the whole message (text and tool calls) is returned at the end.
type Provider interface {
	Stream(ctx context.Context, req Request, onText func(string)) (Msg, error)
}

// Provider names of Conn.Provider.
const (
	OpenAI     = "openai" // any OpenAI-compatible server
	Anthropic  = "anthropic"
	ClaudeCode = "claude-code" // the Claude Code CLI; Farranest never ships it
)

// Conn is one AI connection, key revealed.
type Conn struct {
	Provider string // OpenAI | Anthropic | ClaudeCode
	BaseURL  string // openai: required (http://ollama:11434/v1); anthropic: "" = its API
	Model    string
	Key      string
	// Usage asks an OpenAI-compatible server to report the tokens of a
	// streamed answer (stream_options); for the agents' budget on paid
	// servers. Anthropic always reports them.
	Usage bool
}

var ErrUnknownProvider = errors.New("proveedor de IA desconocido")

// New builds the client for c.Provider. hc is the AI gate's client
// (outbound): no adapter makes its own.
func New(c Conn, hc *http.Client) (Provider, error) {
	if c.Model == "" {
		return nil, errors.New("falta el modelo de IA")
	}
	switch c.Provider {
	case OpenAI:
		return &openAI{c, hc}, nil
	case Anthropic:
		return &anthropic{c, hc}, nil
	case ClaudeCode:
		bin, err := ClaudePath()
		if err != nil {
			return nil, err
		}
		return &claudeCode{c, hc, bin}, nil
	}
	return nil, fmt.Errorf("%w: %q", ErrUnknownProvider, c.Provider)
}

// Usage is the tokens a server says an answer took (0: it didn't say).
type Usage struct{ In, Out int }

// Complete is one system + user answer without tools, for any provider, at
// temperature 0: it is for decisions (is this update safe?), which must
// not change from one call to the next.
func Complete(ctx context.Context, p Provider, system, user string, maxTokens int) (string, Usage, error) {
	m, err := p.Stream(ctx, Request{System: system, Messages: []Msg{{Role: "user", Text: user}}, MaxTokens: maxTokens, Temperature: Zero()}, nil)
	u := Usage{m.InTokens, m.OutTokens}
	if err != nil {
		return "", u, err
	}
	if strings.TrimSpace(m.Text) == "" {
		return "", u, errors.New("respuesta de IA sin contenido")
	}
	return m.Text, u, nil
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
