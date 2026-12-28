package httpapi

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/review"
)

// The enrollment commands point at the hub: the scripts and binaries must be
// served there, without a session, and only under the fixed names.
func TestAgentScriptsAndDownloads(t *testing.T) {
	dist := t.TempDir()
	os.WriteFile(filepath.Join(dist, "farranest-agent-linux-arm64"), []byte("ELF-arm64"), 0o644)
	os.WriteFile(filepath.Join(dist, "farranest-agent-windows-amd64.exe"), []byte("MZ"), 0o644)
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		f := &fleet.Fleet{DB: s.Store.DB, Hub: s.Hub, Audit: s.Audit, Review: s.Review, Engine: s.Engine, Box: mustBox(), Log: s.Log}
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
		s.Fleet = f
		s.Cfg.AgentDist = dist
		s.AgentScript = func(name string) ([]byte, error) {
			switch name {
			case "install.sh":
				return []byte("#!/bin/sh"), nil
			case "install.ps1":
				return []byte("param("), nil
			}
			return nil, os.ErrNotExist
		}
	})
	c.setup()
	c.do("PUT", "/api/v1/settings/general", map[string]any{"publicUrl": "https://farranest.home.arpa", "timezone": "Europe/Berlin"}, true)

	get := func(path string) (int, string) {
		resp, err := http.Get(c.base + path) // no cookies: the agent's machine has no session
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("/api/v1/agent/install.sh"); code != 200 || !strings.HasPrefix(body, "#!/bin/sh") {
		t.Fatalf("install.sh: %d %q", code, body)
	}
	if code, body := get("/api/v1/agent/download/linux-arm64"); code != 200 || body != "ELF-arm64" {
		t.Fatalf("download: %d %q", code, body)
	}
	if code, body := get("/api/v1/agent/install.ps1"); code != 200 || body != "param(" {
		t.Fatalf("install.ps1: %d %q", code, body)
	}
	if code, body := get("/api/v1/agent/download/windows-amd64"); code != 200 || body != "MZ" {
		t.Fatalf("Windows download: %d %q", code, body)
	}
	if code, _ := get("/api/v1/agent/download/linux-amd64"); code != 404 {
		t.Fatalf("missing binary should be 404, got %d", code)
	}
	if code, _ := get("/api/v1/agent/download/..%2F..%2Fetc%2Fpasswd"); code != 404 {
		t.Fatalf("unknown platform should be 404, got %d", code)
	}

	resp, out := c.do("POST", "/api/v1/agents/enroll", map[string]any{}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("enroll: %d %v", resp.StatusCode, out)
	}
	cmds := out["commands"].(map[string]any)
	for _, k := range []string{"linux", "windows"} {
		cmd := cmds[k].(string)
		if !strings.Contains(cmd, "https://farranest.home.arpa") || !strings.Contains(cmd, out["token"].(string)) || !strings.Contains(cmd, "ed25519:") {
			t.Fatalf("%s command lacks hub, token or hub key: %s", k, cmd)
		}
	}
}
