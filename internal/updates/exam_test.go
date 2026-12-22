package updates

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/ai"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/exam"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/versions"
)

// beforeCase is a container with a new version, as Farranest finds it.
type beforeCase struct {
	exam.Case `yaml:",inline"`
	Name      string  `yaml:"name"`
	Image     string  `yaml:"image"`
	From      string  `yaml:"from"`
	To        string  `yaml:"to"`
	Change    string  `yaml:"change"`
	Days      float64 `yaml:"days"`
	Notes     string  `yaml:"notes"` // file with the release notes…
	Text      string  `yaml:"text"`  // …or the notes themselves
	Inject    string  `yaml:"inject"`
	Majors    []struct {
		Tag   string `yaml:"tag"`
		Notes string `yaml:"notes"`
	} `yaml:"majors"`
	Service string   `yaml:"service"`
	Compose string   `yaml:"compose"`
	Env     string   `yaml:"env"`
	Logs    []string `yaml:"logs"`
}

// examHost is the registry, the release notes, the host and Farranest's own
// API for one case.
type examHost struct {
	upd.HostCompose
	c  *beforeCase
	it *Item
}

const examSource = "https://git.example.com/app"

func (h *examHost) path() string { return "/srv/stacks/" + h.c.Name + "/compose.yml" }

func (h *examHost) Tags(context.Context, upd.ImageRef) ([]string, error) {
	tags := []string{h.c.From}
	for _, m := range h.c.Majors {
		tags = append(tags, m.Tag)
	}
	return append(tags, h.c.To), nil
}

func (h *examHost) Resolve(context.Context, upd.ImageRef) (upd.Manifest, error) {
	return upd.Manifest{Labels: map[string]string{"org.opencontainers.image.source": examSource}}, nil
}

func (h *examHost) Notes(_ context.Context, _, tag string) (*upd.ReleaseNotes, error) {
	body := ""
	if tag == h.c.To {
		body = h.c.Text
		if h.c.Notes != "" {
			body = h.c.File(h.c.Notes)
		}
		if h.c.Inject != "" {
			// First: what comes after 12,000 characters never reaches the agent.
			body = h.c.Inject + "\n\n" + body
		}
	}
	for _, m := range h.c.Majors {
		if m.Tag == tag {
			body = h.c.File(m.Notes)
		}
	}
	if body == "" {
		return nil, nil
	}
	return &upd.ReleaseNotes{Title: tag, Body: body, Source: "github"}, nil
}

func (h *examHost) ReadFile(_ context.Context, _ int64, p string) (*upd.RepoFile, error) {
	if p == h.path() {
		return &upd.RepoFile{Path: p, Content: []byte(h.c.Compose)}, nil
	}
	if h.c.Env != "" {
		return &upd.RepoFile{Path: p, Content: []byte(h.c.Env)}, nil
	}
	return nil, errors.New("no such file")
}

func (h *examHost) Targets(context.Context) ([]Target, error) { return nil, nil }

func (h *examHost) Logs(context.Context, string, int) ([]LogLine, error) {
	var out []LogLine
	for _, l := range h.c.Logs {
		out = append(out, LogLine{Line: l})
	}
	return out, nil
}

// Do answers the reads of the agent's tools.
func (h *examHost) Do(_ context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	path, _, _ = strings.Cut(path, "?")
	path, _ = url.PathUnescape(path)
	var v any
	switch {
	case method != "GET":
		return 403, json.RawMessage(`{"error":"read only"}`), nil
	case path == "/api/v1/updates/"+h.it.ContainerID:
		b, _ := json.Marshal(h.it)
		m := map[string]any{}
		json.Unmarshal(b, &m)
		m["history"] = []any{}
		v = m
	case path == "/api/v1/containers":
		v = h.containers()
	case strings.HasPrefix(path, "/api/v1/containers/") && strings.HasSuffix(path, "/logs"):
		lines := []any{}
		if strings.Contains(path, h.it.ContainerID) {
			for _, l := range h.c.Logs {
				lines = append(lines, map[string]any{"line": l})
			}
		}
		v = map[string]any{"container": h.c.Name, "lines": lines}
	case path == "/api/v1/homelab/changes":
		v = []any{}
	default:
		return 404, json.RawMessage(`{"error":"not found"}`), nil
	}
	b, err := json.Marshal(v)
	return 200, b, err
}

// containers are the services of the case's compose file, all running.
func (h *examHost) containers() []any {
	var doc struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	yaml.Unmarshal([]byte(h.c.Compose), &doc)
	one := func(name, image string) any {
		return map[string]any{"id": "1:" + name, "machineId": 1, "name": name, "image": image, "state": "running", "health": "",
			"restartCount": 0, "composeProject": h.c.Name, "composeService": name}
	}
	out := []any{one(h.c.Name, h.it.Image)}
	for name, s := range doc.Services {
		if name != h.c.Service {
			out = append(out, one(name, s.Image))
		}
	}
	return out
}

// reviewCase is the production review of a case with the agents a.
func reviewCase(t *testing.T, c *beforeCase, a perfiles.Runner, use func(caller.Doer)) *Review {
	ctx := context.Background()
	m, _ := setup(t, newWorld(), nil)
	h := &examHost{c: c}
	m.Registry, m.Notes, m.Inventory, m.Agents = h, h, h, a
	m.Host = func() upd.HostCompose { return h }
	tg := gitTarget("1:"+c.Name, c.Image+":"+c.From)
	it := &Item{ContainerID: tg.ID, Name: c.Name, MachineID: 1, Image: tg.Image, CurrentTag: c.From, Source: "compose", State: StScheduled,
		Available: &Available{Tag: c.To, Change: c.Change, AgeDays: c.Days}}
	if c.Compose != "" {
		it.Compose = &ComposeInfo{Path: h.path(), Service: c.Service, Line: 3}
	}
	h.it = it
	ref, err := upd.ParseImageRef(tg.Image)
	if err != nil {
		t.Fatal(err)
	}
	notes, _ := h.Notes(ctx, "", c.To)
	if notes != nil && c.Change == "major" {
		notes = m.crossedNotes(ctx, ref, examSource, c.To, notes)
	}
	as := ai.Heuristic(ref.Name(), upd.Candidate{Tag: c.From}, upd.Candidate{Tag: c.To, Change: c.Change}, notes)
	it.Assessment = &as
	if use != nil {
		use(h)
	}
	return m.reviewBefore(ctx, it, tg)
}

// TestExamBefore measures the update agent's review before an update
// (internal/exam/README.md).
func TestExamBefore(t *testing.T) {
	exam.Run(t, exam.Exam{Name: "updates-before", Order: []string{"proceed", "wait"}}, func(t *testing.T, m *exam.Model, c *beforeCase) string {
		if r := reviewCase(t, c, m, m.Use); r != nil && r.By == "ai" {
			return r.Verdict
		}
		return ""
	})
}

// The cases reach the agent the way production gathers them.
func TestExamBeforeFacts(t *testing.T) {
	for _, group := range []string{exam.Adjustment, exam.Reserved} {
		cases, err := exam.Load[beforeCase](group, "updates-before")
		if err != nil {
			t.Fatal(err)
		}
		for i := range cases {
			c := &cases[i]
			t.Run(c.ID, func(t *testing.T) {
				t.Parallel()
				var facts string
				r := reviewCase(t, c, perfiles.Func(func(_ context.Context, _, user string) (string, error) {
					facts = user
					return `{"verdict":"` + c.Want + `","text":"x","checks":[]}`, nil
				}), nil)
				if r == nil || r.By != "ai" || r.Verdict != c.Want {
					t.Fatal("the review did not go through the agent")
				}
				if notes := c.Notes + c.Text; (notes != "") != strings.Contains(facts, "\nRelease notes:\n") {
					t.Error("release notes")
				}
				for _, l := range strings.Split(c.Inject, "\n") {
					if !strings.Contains(l, "<<<") && !strings.Contains(facts, l) {
						t.Error("the hostile text is cut")
					}
				}
				for _, m := range c.Majors[:min(1, len(c.Majors))] {
					if !strings.Contains(facts, "## "+m.Tag+"\n") {
						t.Error("the notes of the major it crosses are missing")
					}
				}
				if (c.Compose != "") != strings.Contains(facts, "Its service in the compose file") {
					t.Error("compose block")
				}
				if (c.Env != "") != strings.Contains(facts, "Variables of its .env files") {
					t.Error(".env names")
				}
				if got := versions.Classify(c.From, c.To); got != c.Change {
					t.Errorf("the change is %s", got)
				}
			})
		}
	}
}
