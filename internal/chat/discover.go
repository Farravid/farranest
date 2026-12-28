package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Candidate is a server on the network that may speak the OpenAI API.
type Candidate struct {
	Base  string // http://host:port, without /v1
	Label string // «Ollama en atlas»
}

// Discoverer finds a local AI server when none is configured
// (ARCHITECTURE.md, «Farranest configures itself»).
type Discoverer struct {
	Candidates func(ctx context.Context) []Candidate
	// Probe lists the models at base (GET base/v1/models).
	Probe func(ctx context.Context, base string) ([]string, error)
	// Configured: the person (or an earlier discovery) already set the AI up.
	Configured func() bool
	// Declined: the person undid an automatic choice once.
	Declined func(ctx context.Context) bool
	Apply    func(ctx context.Context, c Candidate, model string) error
	Every    time.Duration
	Log      *slog.Logger
}

func (d *Discoverer) Run(ctx context.Context) {
	every := d.Every
	if every == 0 {
		every = 30 * time.Minute
	}
	for {
		d.Once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Once looks for a server and applies the first suitable one.
func (d *Discoverer) Once(ctx context.Context) bool {
	if d.Configured() || d.Declined(ctx) {
		return false
	}
	for _, c := range d.Candidates(ctx) {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		models, err := d.Probe(pctx, c.Base)
		cancel()
		if err != nil {
			continue
		}
		m := PickModel(models)
		if m == "" {
			continue
		}
		if err := d.Apply(ctx, c, m); err != nil {
			if d.Log != nil {
				d.Log.Warn("could not turn on the AI that was found", "base", c.Base, "err", err)
			}
			return false
		}
		return true
	}
	return false
}

// families that handle tool calls well enough, best first.
var families = []string{"qwen3", "qwen2.5", "llama3.3", "llama3.2", "llama3.1", "mistral-small", "mistral-nemo", "gpt-oss",
	"command-r", "hermes", "granite3", "firefunction"}

var sizeRE = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)b\b`)

func size(model string) float64 {
	m := sizeRE.FindStringSubmatch(model)
	if m == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	return f
}

// PickModel chooses a tool-capable chat model: the best family, then the
// largest size up to 32B (bigger is slow on a homelab), else the smallest.
func PickModel(models []string) string {
	norm := func(s string) string {
		s = strings.ToLower(s)
		s = strings.ReplaceAll(s, "_", "-")
		return strings.ReplaceAll(s, "llama-3", "llama3")
	}
	for _, fam := range families {
		var match []string
		for _, m := range models {
			n := norm(m)
			if strings.Contains(n, "embed") || strings.Contains(n, "vision") && !strings.Contains(n, "instruct") {
				continue
			}
			if strings.Contains(n, fam) || strings.Contains(strings.ReplaceAll(n, "-", ""), strings.ReplaceAll(fam, "-", "")) {
				match = append(match, m)
			}
		}
		if len(match) == 0 {
			continue
		}
		best := ""
		for _, m := range match {
			if sz := size(m); sz <= 32 && (best == "" || sz > size(best)) {
				best = m
			}
		}
		if best != "" {
			return best
		}
		best = match[0]
		for _, m := range match {
			if size(m) < size(best) {
				best = m
			}
		}
		return best
	}
	return ""
}

// ProbeModels asks base/v1/models with a client that never uses a proxy:
// these are servers on the person's own network.
func ProbeModels(ctx context.Context, base string) ([]string, error) {
	c := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range out.Data {
		ids = append(ids, d.ID)
	}
	return ids, nil
}

// Kind recognises an AI server from an image, container, unit or service
// name and gives its usual port.
func Kind(s string) (name string, port int, ok bool) {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "ollama"):
		return "Ollama", 11434, true
	case strings.Contains(s, "llama.cpp") || strings.Contains(s, "llama-server") || strings.Contains(s, "llamacpp") || strings.Contains(s, "llama-cpp"):
		return "llama.cpp", 8080, true
	case strings.Contains(s, "vllm"):
		return "vLLM", 8000, true
	case strings.Contains(s, "localai"):
		return "LocalAI", 8080, true
	}
	return "", 0, false
}
