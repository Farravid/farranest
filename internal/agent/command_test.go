package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

func commandAgent(t *testing.T) (*Agent, *[]string) {
	t.Helper()
	cfg := &Config{StateDir: t.TempDir()}
	cfg.Allow.Commands = true
	a := &Agent{Cfg: cfg, State: &State{Seed: make([]byte, ed25519.SeedSize)}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ran := &[]string{}
	a.command.run = func(_ context.Context, _, command string, out io.Writer) (int, error) {
		*ran = append(*ran, command)
		io.WriteString(out, "hello\n")
		return 3, nil
	}
	return a, ran
}

func order(a *Agent, n int, command string) agentproto.CommandArgs {
	m := a.State.Fingerprint()
	return agentproto.CommandArgs{ID: fmt.Sprintf("%032x", n), Command: command, Machine: m,
		SHA256: agentproto.CommandDigest(m, command), Expires: time.Now().Add(agentproto.CommandLife)}
}

func send(a *Agent, name string, args any) (r agentproto.Message) {
	b, _ := json.Marshal(args)
	a.Handle(context.Background(), agentproto.Message{Type: "cmd", ID: "1", Name: name, Data: b}, func(m agentproto.Message) { r = m })
	return r
}

func TestApprovedCommandRunsOnce(t *testing.T) {
	a, ran := commandAgent(t)
	q := order(a, 1, "df -h")
	r := send(a, "command.run", q)
	var res agentproto.CommandResult
	json.Unmarshal(r.Data, &res)
	if r.Error != "" || res.Exit != 3 || res.Printed != "hello\n" {
		t.Fatalf("%+v %+v", r, res)
	}
	if r = send(a, "command.run", q); !strings.Contains(r.Error, "already used") {
		t.Errorf("second time: %q", r.Error)
	}
	// A new process of the agent remembers it.
	b, _ := commandAgent(t)
	b.Cfg.StateDir, b.command.run = a.Cfg.StateDir, a.command.run
	if r = send(b, "command.run", q); !strings.Contains(r.Error, "already used") {
		t.Errorf("after a restart: %q", r.Error)
	}
	if len(*ran) != 1 {
		t.Errorf("ran %q", *ran)
	}
}

func TestCommandNotApprovedAsItCameIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Agent, *agentproto.CommandArgs)
		want   string
	}{
		"permission off": {func(a *Agent, _ *agentproto.CommandArgs) { a.Cfg.Allow.Commands = false }, "allow.commands"},
		"another text":   {func(_ *Agent, q *agentproto.CommandArgs) { q.Command += "; reboot" }, "not the one that was approved"},
		"one space more": {func(_ *Agent, q *agentproto.CommandArgs) { q.Command += " " }, "not the one that was approved"},
		"no digest":      {func(_ *Agent, q *agentproto.CommandArgs) { q.SHA256 = "" }, "not the one that was approved"},
		"another machine": {func(_ *Agent, q *agentproto.CommandArgs) {
			q.Machine = "SHA256:other"
			q.SHA256 = agentproto.CommandDigest(q.Machine, q.Command)
		}, "another machine"},
		"digest of another machine": {func(_ *Agent, q *agentproto.CommandArgs) {
			q.SHA256 = agentproto.CommandDigest("SHA256:other", q.Command)
		}, "not the one that was approved"},
		"expired":            {func(_ *Agent, q *agentproto.CommandArgs) { q.Expires = time.Now().Add(-time.Second) }, "expired"},
		"no expiry":          {func(_ *Agent, q *agentproto.CommandArgs) { q.Expires = time.Time{} }, "expired"},
		"for a whole day":    {func(_ *Agent, q *agentproto.CommandArgs) { q.Expires = time.Now().Add(24 * time.Hour) }, "lasts too long"},
		"no ID":              {func(_ *Agent, q *agentproto.CommandArgs) { q.ID = "" }, "no valid ID"},
		"ID with a path":     {func(_ *Agent, q *agentproto.CommandArgs) { q.ID = "../../etc/x" }, "no valid ID"},
		"state not writable": {func(a *Agent, _ *agentproto.CommandArgs) { a.Cfg.StateDir += "/missing" }, "does not run"},
		"list not readable": {func(a *Agent, _ *agentproto.CommandArgs) {
			os.WriteFile(filepath.Join(a.Cfg.StateDir, "commands.json"), []byte("{"), 0o600)
		}, "nothing runs"},
	} {
		t.Run(name, func(t *testing.T) {
			a, ran := commandAgent(t)
			q := order(a, 1, "df -h")
			c.change(a, &q)
			if r := send(a, "command.run", q); !strings.Contains(r.Error, c.want) {
				t.Errorf("answered %q, want %q", r.Error, c.want)
			}
			if len(*ran) != 0 {
				t.Errorf("ran %q", *ran)
			}
		})
	}
}

// A colour between a name and its value would keep the hub from seeing them together.
func TestCommandOutputHidesSecrets(t *testing.T) {
	a, _ := commandAgent(t)
	secret := "hunter2" + "Zq81xWv"
	a.command.run = func(_ context.Context, _, _ string, out io.Writer) (int, error) {
		io.WriteString(out, "DB_PASS"+"WORD=\x1b[32m"+secret+"\x1b[0m\n")
		return 0, nil
	}
	r := send(a, "command.run", order(a, 1, "env"))
	if r.Error != "" || strings.Contains(string(r.Data), secret) || !strings.Contains(string(r.Data), "hidden") {
		t.Errorf("%q %s", r.Error, r.Data)
	}
	a.command.run = func(_ context.Context, _, _ string, out io.Writer) (int, error) {
		io.WriteString(out, "LANG=C\x00DB_PASS\x01"+"WORD="+secret+"\x00HOME=/root\x00")
		return 0, nil
	}
	r = send(a, "command.run", order(a, 2, "cat /proc/1/environ"))
	if r.Error != "" || strings.Contains(string(r.Data), secret) || !strings.Contains(string(r.Data), "HOME=/root") {
		t.Errorf("%q %s", r.Error, r.Data)
	}
}

func TestCommandsAreOffByDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.yml")
	os.WriteFile(path, []byte("hub: https://farranest.example.com\nallow: {edit: true}\ntasks: {enabled: true}\n"), 0o600)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Allow.Commands {
		t.Error("allow.commands is on without asking for it")
	}
	if strings.Contains(PolkitRules(cfg, "farranest-agent"), "allow.commands: ") {
		t.Error("the polkit rule lets commands run")
	}
	cfg.Allow.Commands = true
	if !strings.Contains(PolkitRules(cfg, "farranest-agent"), "  return polkit.Result.YES;\n});") {
		t.Error("the polkit rule does not let them run once allowed")
	}
}

func TestOneCommandAtATimeAndStop(t *testing.T) {
	a, _ := commandAgent(t)
	started := make(chan struct{})
	a.command.run = func(ctx context.Context, _, _ string, _ io.Writer) (int, error) {
		close(started)
		<-ctx.Done()
		return -1, nil
	}
	q := order(a, 1, "sleep 1000")
	got := make(chan agentproto.Message)
	go func() { got <- send(a, "command.run", q) }()
	<-started
	if r := send(a, "command.run", order(a, 2, "ls")); !strings.Contains(r.Error, "another approved command") {
		t.Errorf("a second one: %q", r.Error)
	}
	if r := send(a, "command.stop", agentproto.CommandArgs{ID: fmt.Sprintf("%032x", 9)}); r.Error == "" {
		t.Error("stopped a command that is not running")
	}
	if r := send(a, "command.stop", agentproto.CommandArgs{ID: q.ID}); r.Error != "" {
		t.Error(r.Error)
	}
	var res agentproto.CommandResult
	json.Unmarshal((<-got).Data, &res)
	if res.Ended != "stopped" || res.Exit != -1 {
		t.Errorf("%+v", res)
	}
}

func TestCappedKeepsBothEnds(t *testing.T) {
	var c capped
	io.WriteString(&c, "first\n")
	for range 1000 {
		c.Write([]byte(strings.Repeat("x", 1000)))
	}
	io.WriteString(&c, "last\n")
	s, dropped := c.result()
	if !strings.HasPrefix(s, "first\n") || !strings.HasSuffix(s, "last\n") || dropped == 0 || len(s) > agentproto.CommandOutput+100 {
		t.Errorf("%d bytes, %d dropped", len(s), dropped)
	}
}

// The cut leaves the end of a private key without its header.
func TestCutOutputHidesTheEndOfAKey(t *testing.T) {
	line := strings.Repeat("Qk9ndXM", 9)
	var c capped
	io.WriteString(&c, "first\n"+strings.Repeat("x\n", cappedHalf)+"-----BEGIN "+"PRIVATE KEY-----\n")
	io.WriteString(&c, strings.Repeat(line+"\n", cappedHalf/len(line)))
	io.WriteString(&c, "-----END "+"PRIVATE KEY-----\nlast\n")
	s, _ := c.result()
	if strings.Contains(s, "Qk9ndXM") || !strings.HasSuffix(s, "\nlast\n") {
		t.Errorf("%.300q", s[max(0, len(s)-300):])
	}
}
