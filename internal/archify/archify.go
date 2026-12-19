// Package archify is the wire contract between the hub and the optional
// farranest-archify container (cmd/farranest-archify), and the hub's client.
// The container carries Node, Chromium and a pinned copy of archify
// (Apache-2.0, third_party/archify); the hub stays without Node. They talk
// HTTP over a Unix socket in a volume only the two mount, like the scanner.
//
// The container decides nothing: it validates and renders the IR it is given
// with archify's own gates, optionally takes captures and builds a story
// page, and says what archify said.
package archify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// DefaultSocket is FARRANEST_ARCHIFY_SOCKET's default.
const DefaultSocket = "/run/farranest-archify/archify.sock"

// MaxResponse bounds what the hub reads back (an HTML page is about 1.3 MB,
// four PNG captures a few MB more).
const MaxResponse = 48 << 20

// FinalizeRequest asks for one diagram: `archify finalize <type> <ir>
// --quality <q>` and, only when it passes, the captures and the story page.
type FinalizeRequest struct {
	// Name is the diagram's file name without extension ("overview").
	Name string `json:"name"`
	// Type is the diagram type ("architecture", "dataflow", …).
	Type string          `json:"type"`
	IR   json.RawMessage `json:"ir"`
	// Quality is "showcase" (default) or "standard".
	Quality string `json:"quality,omitempty"`
	// Captures: also run `visual-check --summary --require-provenance` and
	// return its light and dark screenshots at 1440×900.
	Captures bool `json:"captures,omitempty"`
	// Story is a story brief (`<name>.story.json`): when the diagram passes,
	// `story stage` builds its page from the two.
	Story json.RawMessage `json:"story,omitempty"`
}

// Diagnostic is one finding of a gate, as archify reports it.
type Diagnostic struct {
	Code     string   `json:"code"`
	Severity string   `json:"severity,omitempty"`
	Message  string   `json:"message"`
	Path     string   `json:"path,omitempty"`
	Identity string   `json:"identity,omitempty"`
	Fixes    []string `json:"fixes,omitempty"`
}

// Capture is one screenshot of a passing diagram.
type Capture struct {
	Theme  string `json:"theme"` // light | dark
	Width  int    `json:"width"`
	Height int    `json:"height"`
	PNG    []byte `json:"png"`
}

// FinalizeResult is what archify said. OK means every gate of finalize
// passed; then HTML is the page and the rest is advisory.
type FinalizeResult struct {
	OK bool `json:"ok"`
	// FailedGate is validate | deliver | check | browser-check when !OK.
	FailedGate  string       `json:"failedGate,omitempty"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
	HTML        string       `json:"html,omitempty"`
	// Review is finalize's visualReviewRecommendation and
	// layoutReviewRecommendation, verbatim (advisory signals such as
	// resolved crossings), for the model's placement round.
	Review json.RawMessage `json:"review,omitempty"`
	// Visual are the visual-check's diagnostics (containment, readability)
	// when captures were asked for.
	Visual   []Diagnostic `json:"visual,omitempty"`
	Captures []Capture    `json:"captures,omitempty"`
	// Stage is the story page, StageError why archify refused to build it.
	Stage      string `json:"stage,omitempty"`
	StageError string `json:"stageError,omitempty"`
	DurationMs int64  `json:"durationMs"`
}

// Reference is the authoring guidance of the pinned archify for one diagram
// type: what the agent's prompt quotes, so it always matches the renderer.
type Reference struct {
	Version string `json:"version"`
	// AuthoringDefaults is references/authoring-defaults.md.
	AuthoringDefaults string `json:"authoringDefaults"`
	// LayoutRepair is references/architecture-layout-repair.md (architecture only).
	LayoutRepair string `json:"layoutRepair,omitempty"`
	// StoryAuthoring is references/story-authoring.md.
	StoryAuthoring string `json:"storyAuthoring,omitempty"`
	Schema         string `json:"schema"`
	CommonSchema   string `json:"commonSchema"`
	Example        string `json:"example"`
	// Brands are the ids of archify's built-in brand marks.
	Brands []string `json:"brands"`
}

// Health is GET /healthz.
type Health struct {
	Version string `json:"version"`
}

// Client talks to the container over its socket.
type Client struct {
	Socket string
	hc     *http.Client
}

func New(socket string) *Client {
	if socket == "" {
		socket = DefaultSocket
	}
	return &Client{Socket: socket, hc: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}}
}

// ErrUnavailable: nothing listens on the socket (the container is not
// running, or the map profile is off).
var ErrUnavailable = errors.New("the farranest-archify container is not running")

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://archify"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) {
			return ErrUnavailable
		}
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse+1))
	if err != nil {
		return err
	}
	if len(b) > MaxResponse {
		return errors.New("farranest-archify: response too large")
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(b, &e)
		if e.Error == "" {
			e.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return errors.New("farranest-archify: " + e.Error)
	}
	return json.Unmarshal(b, out)
}

// Health says whether the container answers, and its archify version.
func (c *Client) Health(ctx context.Context) (Health, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var h Health
	err := c.do(ctx, http.MethodGet, "/healthz", nil, &h)
	return h, err
}

// Finalize runs one diagram through archify. A diagram that fails a gate is
// not an error: the result says which gate and why.
func (c *Client) Finalize(ctx context.Context, r FinalizeRequest) (FinalizeResult, error) {
	var res FinalizeResult
	err := c.do(ctx, http.MethodPost, "/finalize", r, &res)
	return res, err
}

// Reference returns the authoring guidance for a diagram type.
func (c *Client) Reference(ctx context.Context, diagramType string) (Reference, error) {
	var ref Reference
	err := c.do(ctx, http.MethodGet, "/reference?type="+diagramType, nil, &ref)
	return ref, err
}
