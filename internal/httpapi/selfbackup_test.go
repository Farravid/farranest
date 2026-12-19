package httpapi

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/backup"
	"github.com/farravid/farranest/internal/settings"
)

func TestSelfBackupDownloadAndSchedule(t *testing.T) {
	data := t.TempDir()
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Cfg.DataDir = data
		s.Backup = &backup.Auto{DB: s.Store.DB, DataDir: data, Version: "1.0.0", Box: s.Settings.Box, Log: s.Log,
			Conf: func() settings.SelfBackup { return s.Settings.Get().SelfBackup }}
	})
	c.setup()

	resp, err := c.hc.Get(c.base + "/api/v1/system/backup")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), `attachment; filename="farranest-`) {
		t.Fatalf("download: %d %v", resp.StatusCode, resp.Header)
	}
	file := filepath.Join(t.TempDir(), "copy.db")
	os.WriteFile(file, body, 0o600)
	if m, err := backup.Check(context.Background(), file, c.srv.Settings.Box); err != nil || m.Version != "test" {
		t.Fatalf("the download is a copy this Farranest restores: %+v %v", m, err)
	}
	if left, _ := filepath.Glob(filepath.Join(data, ".export-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}

	// A key never takes the whole database, whatever its scopes.
	admin := c.newKey("ops", []string{"admin", "read"}, false)
	if code, _ := c.bearer(admin, "GET", "/api/v1/system/backup", nil); code != 403 {
		t.Fatalf("key: %d", code)
	}

	if _, out := c.do("GET", "/api/v1/system/backup/status", nil, false); out["dir"] != filepath.Join(data, "backups") || out["last"] != nil {
		t.Fatalf("status: %v", out)
	}
	for _, bad := range []map[string]any{
		{"enabled": true, "dir": "relative/path", "everyHours": 24, "keep": 7},
		{"enabled": true, "dir": "", "everyHours": 0, "keep": 7},
		{"enabled": true, "dir": "", "everyHours": 24, "keep": 0},
	} {
		if resp, _ := c.do("PUT", "/api/v1/settings/selfbackup", bad, true); resp.StatusCode != 400 {
			t.Fatalf("%v: %d", bad, resp.StatusCode)
		}
	}
	out := filepath.Join(t.TempDir(), "copies")
	resp2, set := c.do("PUT", "/api/v1/settings/selfbackup", map[string]any{"enabled": true, "dir": out, "everyHours": 12, "keep": 3}, true)
	if resp2.StatusCode != 200 || set["selfBackup"].(map[string]any)["keep"] != 3.0 {
		t.Fatalf("save: %d %v", resp2.StatusCode, set)
	}
	c.srv.Backup.Tick(context.Background())
	if _, st := c.do("GET", "/api/v1/system/backup/status", nil, false); st["dir"] != out || st["last"].(map[string]any)["error"] != nil {
		t.Fatalf("after a copy: %v", st)
	}
}
