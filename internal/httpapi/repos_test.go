package httpapi

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"testing"
)

// Creating a repository runs restic init as root: only a person who is an
// admin may ask for it, and never where Farranest already has one.
func TestReposInitWho(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	const path = "/api/v1/backups/repos/init"
	in := map[string]any{"machineId": local, "name": "Disk", "url": "/mnt/disk/repo", "passwordFile": "/root/pw", "passwordSaved": true}

	key := c.newKey("n8n", []string{"read", "admin", "destructive"}, false)
	if code, out := c.bearer(key, "POST", path, in); code != 403 || out["required"] != "session" {
		t.Errorf("admin key: %d %v", code, out)
	}

	pw := "a-fairly-long-key"
	if resp, out := c.do("POST", "/api/v1/users", map[string]any{"username": "robin", "password": pw, "role": "viewer"}, true); resp.StatusCode != 201 {
		t.Fatalf("viewer: %d %v", resp.StatusCode, out)
	}
	jar, _ := cookiejar.New(nil)
	v := &client{t: t, base: c.base, hc: &http.Client{Jar: jar}}
	_, out := v.do("POST", "/api/v1/auth/login", map[string]string{"username": "robin", "password": pw}, false)
	v.csrf, _ = out["csrf"].(string)
	if resp, out := v.do("POST", path, in, true); resp.StatusCode != 403 || out["required"] != "admin" {
		t.Errorf("viewer: %d %v", resp.StatusCode, out)
	}

	if _, err := c.srv.Store.DB.ExecContext(context.Background(), `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		local, "Disk", "/mnt/disk/repo", "/root/pw", "[]", "", "sam", 1); err != nil {
		t.Fatal(err)
	}
	if resp, out := c.do("POST", path, in, true); resp.StatusCode != 409 || out["error"] != "repo_exists" {
		t.Errorf("known repository: %d %v", resp.StatusCode, out)
	}
}
