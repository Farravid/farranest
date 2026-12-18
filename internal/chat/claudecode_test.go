package chat

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/farravid/farranest/internal/llm"
)

// claudeCard is what the Claude Code CLI prints when the model asks to
// restart a container (stream-json; the llm package tests it in full).
const claudeCard = `{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":100,"output_tokens":1}}}}
{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}}
{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"I will restart it."}}}
{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_0","name":"mcp__farranest__restart_container","input":{}}}}
{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"container\":\"1:jellyfin\"}"}}}
{"type":"stream_event","event":{"type":"message_stop"}}
`

// In the chat, a change asked through Claude Code is a card, as with any
// other model: the CLI never runs it.
func TestClaudeCodeChatCard(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "out"), []byte(claudeCard), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(d, "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat > /dev/null\ncat '"+d+"/out'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := llm.ClaudeBin
	llm.ClaudeBin = bin
	t.Cleanup(func() { llm.ClaudeBin = old })
	p, err := llm.New(llm.Conn{Provider: llm.ClaudeCode, Model: "sonnet", Key: "tok"}, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	e.svc.Provider = func() (llm.Provider, Info) {
		return p, Info{Enabled: true, Provider: "claude-code", Model: "sonnet"}
	}
	conv, _ := e.svc.Create(context.Background(), sam.UserID, "")
	rec := e.send(t, sam, conv.ID, "Restart jellyfin")
	if len(e.doer.list()) != 0 {
		t.Fatalf("ran %+v", e.doer.list())
	}
	if done := rec.find("done"); len(done) != 1 || done[0]["awaiting"] != true || len(rec.find("delta")) == 0 {
		t.Fatalf("%v", rec.events)
	}
	actionID(t, rec)
}
