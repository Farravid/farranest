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
	"slices"
	"strings"
	"sync/atomic"
)

// ToolCall is one tool the model asked for.
type ToolCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

// Msg is one message of the conversation as the model sees it.
type Msg struct {
	Role string // user | assistant | tool
	Text string
	// Images go with a user message (a screenshot to review).
	Images []Image
	Calls  []ToolCall // assistant
	// Tool results.
	CallID string
	Name   string
	// Tokens the server says this answer took (0: it didn't say).
	InTokens, OutTokens int
	// CutShort: the answer stopped at the request's MaxTokens.
	CutShort bool
}

// Image is one picture for the model: Mime is "image/png", "image/jpeg"…
type Image struct {
	Mime string
	Data []byte
}

// ErrNoImages: the model or its server does not take images. The caller
// can ask again without them.
var ErrNoImages = errors.New("The AI model does not accept images")

func hasImages(msgs []Msg) bool {
	for _, m := range msgs {
		if len(m.Images) > 0 {
			return true
		}
	}
	return false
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
	// Schema is the JSON schema the answer must follow (nil: free text). A
	// server that refuses it is asked again without it, and the Claude Code
	// CLI never gets it: the prompt must describe the answer too, and the
	// caller must check it.
	Schema map[string]any
	// Reasoning is how much the model may reason before it answers: one of the
	// Reasoning* levels, "" for the server's own. A server that refuses it is
	// asked again without it; the Claude Code CLI never gets it.
	Reasoning string
}

// Levels of Request.Reasoning. An OpenAI-compatible server gets them as
// reasoning_effort, and "off" also as thinking_budget_tokens 0, which is what
// llama.cpp servers understand. Anthropic gets output_config.effort, where
// "off" is "low": its current models always reason.
const (
	ReasoningOff  = "off"
	ReasoningLow  = "low"
	ReasoningHigh = "high"
)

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

var ErrUnknownProvider = errors.New("Unknown AI provider")

// New builds the client for c.Provider. hc is the AI gate's client
// (outbound): no adapter makes its own.
func New(c Conn, hc *http.Client) (Provider, error) {
	if c.Model == "" {
		return nil, errors.New("The AI model is missing")
	}
	switch c.Provider {
	case OpenAI:
		return &openAI{cfg: c, c: hc}, nil
	case Anthropic:
		return &anthropic{cfg: c, c: hc}, nil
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
	return CompleteImages(ctx, p, system, user, nil, maxTokens)
}

// CompleteImages is Complete with images in the user message. A model that
// does not take them fails with ErrNoImages.
func CompleteImages(ctx context.Context, p Provider, system, user string, images []Image, maxTokens int) (string, Usage, error) {
	return answer(ctx, p, Request{System: system, Messages: []Msg{{Role: "user", Text: user, Images: images}}, MaxTokens: maxTokens, Temperature: Zero()})
}

// Ask is Complete for a request with more to say (its schema, how much to
// reason).
func Ask(ctx context.Context, p Provider, r Request) (string, Usage, error) { return answer(ctx, p, r) }

func answer(ctx context.Context, p Provider, r Request) (string, Usage, error) {
	m, err := p.Stream(ctx, r, nil)
	u := Usage{m.InTokens, m.OutTokens}
	if err != nil {
		return "", u, err
	}
	if strings.TrimSpace(m.Text) == "" {
		return "", u, errors.New("The AI answer has no content")
	}
	return m.Text, u, nil
}

func maxTokens(r Request) int {
	if r.MaxTokens > 0 {
		return r.MaxTokens
	}
	return 1500
}

// reasoningRoom is what a model that reasons gets on top of the answer's
// limit, which is set for the answer alone.
const reasoningRoom = 4000

// ErrSchema: the server says the answer it gave does not follow the schema.
var ErrSchema = errors.New("The AI's answer does not have the shape it was asked for")

// ErrOnlyReasoned: the model works, but it never got to the answer.
var ErrOnlyReasoned = errors.New("The AI reached its answer limit while still reasoning")

// thinker gives an answer's limit room to reason. A limit is only a ceiling, so
// the room goes in the first request: finding out that the model reasons by
// letting it spend the whole limit would throw that answer away.
type thinker struct{ reasons, noRoom atomic.Bool }

// ask sends r with room to reason, unless its limit has it already, the
// server refused a limit that large, or r asks for no reasoning; a model that
// reasons all the same, up to the limit, is asked once more with the room.
func (t *thinker) ask(r Request, send func(Request) (Msg, error)) (Msg, error) {
	r.MaxTokens = maxTokens(r)
	tight := r
	small := r.MaxTokens <= reasoningRoom && !t.noRoom.Load()
	roomy := small && (r.Reasoning != ReasoningOff || t.reasons.Load())
	if roomy {
		r.MaxTokens += reasoningRoom
	}
	m, err := send(r)
	var he *httpError
	if roomy && errors.As(err, &he) && (he.status == 400 || he.status == 422) && strings.Contains(strings.ToLower(he.body), "token") {
		if m2, err2 := send(tight); err2 == nil {
			t.noRoom.Store(true)
			m, err = m2, nil
		}
	}
	if err == nil && small && !roomy && silent(m) {
		t.reasons.Store(true)
		in, out := m.InTokens, m.OutTokens
		r.MaxTokens += reasoningRoom
		m, err = send(r)
		m.InTokens += in
		m.OutTokens += out
		if err != nil {
			err = fmt.Errorf("%w (%w)", ErrOnlyReasoned, err)
		}
	}
	if err == nil && silent(m) {
		err = ErrOnlyReasoned
	}
	return m, err
}

// options remembers what this client's server refuses of a request.
type options struct{ noSchema, noTemperature, noReasoning atomic.Bool }

// ask sends r, and again without the option the server's refusal names. A
// refusal that names none may still be about the schema or the reasoning
// (servers word it in many ways), so they go too, one by one; a request that is
// wrong for another reason fails again the same.
func (o *options) ask(r Request, send func(Request) (Msg, error)) (Msg, error) {
	if o.noSchema.Load() {
		r.Schema = nil
	}
	if o.noTemperature.Load() {
		r.Temperature = nil
	}
	if o.noReasoning.Load() {
		r.Reasoning = ""
	}
	first := error(nil)
	var dropped []*atomic.Bool
	for {
		m, err := send(r)
		if err == nil {
			for _, d := range dropped {
				d.Store(true)
			}
			return m, nil
		}
		if first == nil {
			first = err
		}
		var he *httpError
		if !errors.As(err, &he) || !slices.Contains([]int{400, 404, 415, 422, 500, 501}, he.status) {
			return m, first
		}
		body := strings.ToLower(he.body)
		switch {
		case r.Temperature != nil && strings.Contains(body, "temperature"):
			r.Temperature, dropped = nil, append(dropped, &o.noTemperature)
		case r.Reasoning != "" && (strings.Contains(body, "effort") || strings.Contains(body, "reason") || strings.Contains(body, "thinking")):
			r.Reasoning, dropped = "", append(dropped, &o.noReasoning)
		case r.Schema != nil:
			r.Schema, dropped = nil, append(dropped, &o.noSchema)
		case r.Reasoning != "":
			r.Reasoning, dropped = "", append(dropped, &o.noReasoning)
		default:
			return m, first
		}
	}
}

// silent: the answer was cut before it said anything or finished a tool call.
func silent(m Msg) bool {
	if !m.CutShort || strings.TrimSpace(m.Text) != "" {
		return false
	}
	return len(m.Calls) == 0 || slices.ContainsFunc(m.Calls, func(c ToolCall) bool { return !json.Valid(c.Args) })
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
		return nil, &httpError{resp.StatusCode, snippet}
	}
	return resp, nil
}

type httpError struct {
	status int
	body   string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("The AI answered HTTP %d: %s", e.status, e.body)
}

// imageRefusal turns a server's refusal of the request's images into
// ErrNoImages. Only when the request had images, the server said no with a
// client error (or llama.cpp's 500), and its words name images and refuse
// them: any other failure stays as it was.
func imageRefusal(err error, r Request) error {
	var he *httpError
	if !hasImages(r.Messages) || !errors.As(err, &he) {
		return err
	}
	switch he.status {
	case 400, 404, 415, 422, 500:
	default:
		return err
	}
	b := strings.ToLower(he.body)
	media := false
	for _, w := range []string{"image", "vision", "multimodal", "multi-modal"} {
		media = media || strings.Contains(b, w)
	}
	if !media {
		return err
	}
	for _, w := range []string{"not support", "doesn't support", "does not support", "unsupported", "only supported",
		"not a multimodal", "no endpoints found", "not enabled", "missing data required for image"} {
		if strings.Contains(b, w) {
			return fmt.Errorf("%w (%s)", ErrNoImages, err)
		}
	}
	return err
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
