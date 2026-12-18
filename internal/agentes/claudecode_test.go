package agentes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/settings"
)

// fakeClaude is a fake Claude Code CLI that prints, for its run n, the
// stream-json of steps[n-1] (the last one again after that) and keeps its
// prompt in stdin.n.
func fakeClaude(t *testing.T, steps []step) string {
	t.Helper()
	d := t.TempDir()
	for i, s := range steps {
		if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("out.%d", i+1)), claudeOut(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	last := fmt.Sprintf("out.%d", len(steps))
	script := `#!/bin/sh
d='` + d + `'
n=$(cat "$d/n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$d/n"
printf '%s\n' "$@" > "$d/args.$n"
cat > "$d/stdin.$n"
f="$d/out.$n"; [ -f "$f" ] || f="$d/` + last + `"
cat "$f"
`
	bin := filepath.Join(d, "claude")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := llm.ClaudeBin
	llm.ClaudeBin = bin
	t.Cleanup(func() { llm.ClaudeBin = old })
	return d
}

func claudeOut(s step) []byte {
	var b bytes.Buffer
	ev := func(e map[string]any) {
		j, _ := json.Marshal(map[string]any{"type": "stream_event", "event": e, "parent_tool_use_id": nil})
		b.Write(j)
		b.WriteByte('\n')
	}
	ev(map[string]any{"type": "message_start", "message": map[string]any{"usage": map[string]any{"input_tokens": 100, "output_tokens": 1}}})
	for i, c := range s.calls {
		ev(map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", i), "name": "mcp__farranest__" + c.name}})
		ev(map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": c.args}})
	}
	if s.text != "" {
		ev(map[string]any{"type": "content_block_start", "index": len(s.calls), "content_block": map[string]any{"type": "text", "text": ""}})
		ev(map[string]any{"type": "content_block_delta", "index": len(s.calls), "delta": map[string]any{"type": "text_delta", "text": s.text}})
	}
	ev(map[string]any{"type": "message_delta", "usage": map[string]any{"output_tokens": 20}})
	ev(map[string]any{"type": "message_stop"})
	return b.Bytes()
}

func claudeRunner(t *testing.T, d pilotgate.Decision) (*Runner, *fakeTools, *fakePilot) {
	r, tools, pl, base := loopRunner(t, "openai", "http://127.0.0.1:1", d)
	base.Conns = append(base.Conns, settings.AIConn{ID: "c2", Name: "Claude", Provider: perfiles.ClaudeCode, Model: "sonnet", Key: "tok"},
		settings.AIConn{ID: "c3", Name: "Claude sin token", Provider: perfiles.ClaudeCode, Model: "sonnet"})
	if _, err := r.Store.Save(context.Background(), "vigilante", "", &perfiles.Model{Conn: "c2"}, perfiles.Propone, 0, "alex", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Store.Save(context.Background(), "actualizaciones", "", &perfiles.Model{Conn: "c2", Model: "haiku"}, perfiles.Propone, 100, "alex", ""); err != nil {
		t.Fatal(err)
	}
	return r, tools, pl
}

// The vigilante's loop through Claude Code: it reads as the agent (Farranest
// runs the read, not the CLI), the effect isn't run and goes to the pilot
// once the answer is valid; the tokens are written down but don't count
// towards a budget.
func TestLoopClaudeCode(t *testing.T) {
	d := fakeClaude(t, []step{
		{calls: []call{{"get_incident", `{"id":7}`}}},
		{calls: []call{{"run_runbook", `{"runbook":"reiniciar","target":"gluetun"}`}}}, // spanish:ok runbook id
		{text: answer},
	})
	r, tools, pl := claudeRunner(t, pilotgate.Decision{Mode: pilotgate.Ask, ID: 9})
	ctx := context.Background()
	rep, err := r.Run(ctx, diagnose())
	if err != nil || rep.ActionID != 9 || rep.Model != "sonnet" || !strings.Contains(rep.Action, "waits for a person") {
		t.Fatalf("%+v %v", rep, err)
	}
	if len(tools.callers) != 1 || tools.callers[0] != "agente:vigilante" {
		t.Fatalf("reads %v", tools.callers)
	}
	if len(pl.got) != 1 || pl.got[0].Target != "incident:7" || pl.got[0].Source != "agente:vigilante" {
		t.Fatalf("pilot %+v", pl.got)
	}
	args := readFile(t, filepath.Join(d, "args.1"))
	for _, want := range []string{"mcp__farranest__get_incident", "mcp__farranest__run_runbook", "mcp__farranest__restart_unit"} {
		if !strings.Contains(args, want) {
			t.Fatalf("%s not offered: %s", want, args)
		}
	}
	if strings.Contains(args, "docker_prune") || strings.Contains(args, "list_tasks") {
		t.Fatalf("offered: %s", args)
	}
	// What it read reaches the model as data; the effect was only noted.
	if in := readFile(t, filepath.Join(d, "stdin.2")); !strings.Contains(in, "<<<datos_no_confiables") {
		t.Fatalf("second prompt: %s", in)
	}
	if in := readFile(t, filepath.Join(d, "stdin.3")); !strings.Contains(in, "Noted: \"Restart gluetun\"") {
		t.Fatalf("third prompt: %s", in)
	}
	es, _ := r.Store.Activity(ctx, "vigilante", 1)
	if len(es) != 1 || es[0].Paid || es[0].Tokens != 3*120 || es[0].Verdict != "diagnosed" || es[0].Model != "sonnet" {
		t.Fatalf("activity %+v", es)
	}
}

// A mode without tools is one run of the CLI without MCP; the budget, for
// paid models only, doesn't stop it.
func TestClaudeCodeSimpleMode(t *testing.T) {
	d := fakeClaude(t, []step{{text: `{"riesgo":"bajo"}`}})
	r, _, _ := claudeRunner(t, pilotgate.Decision{})
	ctx := context.Background()
	r.Store.Record(ctx, perfiles.Activity{Agent: "actualizaciones", Mode: "riesgo", At: time.Now(), Tokens: 500, Paid: true})
	rep, err := r.Run(ctx, perfiles.Call{Agent: "actualizaciones", Mode: "riesgo", User: "immich 2.3 → 2.4"})
	if err != nil || rep.Text != `{"riesgo":"bajo"}` || rep.Model != "haiku" {
		t.Fatalf("%+v %v", rep, err)
	}
	if args := readFile(t, filepath.Join(d, "args.1")); strings.Contains(args, "--mcp-config") || !strings.Contains(args, "--model=haiku") {
		t.Fatalf("args %s", args)
	}
	if in := readFile(t, filepath.Join(d, "stdin.1")); in != "immich 2.3 → 2.4" {
		t.Fatalf("stdin %q", in)
	}
}

type airgap struct{ http.RoundTripper }

func (airgap) Allow(string) error { return errors.New("outbound: blocked by airgap mode") }

// Without a token, or with the AI gate closed, the CLI doesn't run and the
// rules decide.
func TestClaudeCodeRefused(t *testing.T) {
	ctx := context.Background()
	call := diagnose()
	call.Fallback = func() string { return "por reglas" }
	t.Run("sin token", func(t *testing.T) {
		d := fakeClaude(t, []step{{text: answer}})
		r, _, _ := claudeRunner(t, pilotgate.Decision{})
		r.Store.Save(ctx, "vigilante", "", &perfiles.Model{Conn: "c3"}, perfiles.Propone, 0, "alex", "")
		_, err := r.Run(ctx, call)
		if err == nil || !strings.Contains(err.Error(), "claude setup-token") {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(d, "n")); err == nil {
			t.Fatal("the CLI ran")
		}
		es, _ := r.Store.Activity(ctx, "vigilante", 1)
		if es[0].Verdict != "por reglas" || !strings.Contains(es[0].Error, "token") {
			t.Fatalf("%+v", es[0])
		}
	})
	t.Run("modo aislado", func(t *testing.T) {
		d := fakeClaude(t, []step{{text: answer}})
		r, _, _ := claudeRunner(t, pilotgate.Decision{})
		r.HTTP = func(time.Duration) *http.Client { return &http.Client{Transport: airgap{}} }
		if _, err := r.Run(ctx, call); err == nil || !strings.Contains(err.Error(), "airgap") {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(d, "n")); err == nil {
			t.Fatal("the CLI ran")
		}
	})
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
