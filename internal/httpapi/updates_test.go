package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/mcp"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/versions"
)

// oneContainer is a host with paperless on it, updated in place.
type oneContainer struct {
	mu    sync.Mutex
	image string
}

func (o *oneContainer) Targets(context.Context) ([]updates.Target, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return []updates.Target{{ID: "1:paperless", MachineID: 1, Local: true, Name: "paperless", Image: o.image, State: "running"}}, nil
}
func (o *oneContainer) Logs(context.Context, string, int) ([]updates.LogLine, error) { return nil, nil }
func (o *oneContainer) Pull(context.Context, upd.ImageRef) (string, error)           { return "sha256:x", nil }
func (o *oneContainer) Recreate(_ context.Context, _ string, r upd.ImageRef) (string, string, error) {
	o.mu.Lock()
	o.image = r.String()
	o.mu.Unlock()
	return "new", "sha256:old", nil
}
func (o *oneContainer) Rollback(context.Context, string, string) (string, error) { return "old", nil }
func (o *oneContainer) Recover(context.Context, string, time.Time) (upd.Recovery, error) {
	return upd.Recovery{}, nil
}

func newUpdatesServer(t *testing.T) (*client, *updates.Manager, *oneContainer) {
	t.Helper()
	host := &oneContainer{image: "ghcr.io/paperless-ngx/paperless-ngx:2.19"}
	world := demo.NewUpdatesWorld(time.Now())
	var m *updates.Manager
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		m = &updates.Manager{DB: s.Store.DB, Settings: func() settings.Updates { return s.Settings.Get().Updates },
			Inventory: host, Registry: world, Assessor: world, Doer: s, Publish: s.Hub.Publish, Review: s.Review,
			InPlace: func() upd.InPlace { return host },
			Infer:   versions.Infer, Select: versions.Select, Classify: versions.Classify,
			AllowedWithoutApproval: versions.AllowedWithoutApproval, Eligible: versions.Eligible, IsDatabase: versions.IsDatabase,
			Unit: time.Millisecond, PollEvery: 2 * time.Millisecond}
		s.Updates = m
	})
	c.setup()
	return c, m, host
}

func TestUpdatesSettingsSecretsAreWriteOnly(t *testing.T) {
	c, _, _ := newUpdatesServer(t)
	if resp, out := c.do("GET", "/api/v1/settings/updates", nil, false); resp.StatusCode != 200 || out["enabled"] != false {
		t.Fatalf("off by default: %d %v", resp.StatusCode, out)
	}
	in := map[string]any{"enabled": true, "checkEveryMinutes": 360, "windows": []map[string]any{{"days": []int{1, 2}, "from": "23:00", "to": "02:00"}},
		"minAgeDays": 3, "verifySeconds": 600, "deployTimeoutSeconds": 900, "defaultMode": "pr", "inPlace": false,
		"git":          map[string]any{"url": "https://git.home.arpa", "token": "git-secret-1", "repos": []map[string]any{{"repo": "alex/homelab", "hostPath": "/srv/stacks", "repoPath": "stacks"}}},
		"registries":   []map[string]any{{"host": "ghcr.io", "username": "alex", "password": "ghcr-secret-2"}},
		"releaseNotes": map[string]any{"github": true, "githubToken": "gh-secret-3"}}
	raw := c.raw("PUT", "/api/v1/settings/updates", in)
	for _, s := range []string{"git-secret-1", "ghcr-secret-2", "gh-secret-3"} {
		if strings.Contains(raw, s) {
			t.Fatalf("secret %s returned: %s", s, raw)
		}
	}
	var out map[string]any
	json.Unmarshal([]byte(raw), &out)
	if out["git"].(map[string]any)["hasToken"] != true || out["registries"].([]any)[0].(map[string]any)["hasPassword"] != true ||
		out["releaseNotes"].(map[string]any)["hasGithubToken"] != true {
		t.Fatalf("has*: %s", raw)
	}
	if b := out["git"].(map[string]any)["repos"].([]any)[0].(map[string]any)["branch"]; b != "main" {
		t.Fatalf("branch default: %v", b)
	}
	stored := c.srv.Settings.Get().Updates
	if stored.Git.Token == "git-secret-1" || c.srv.Settings.Reveal(settings.FieldGitToken, stored.Git.Token) != "git-secret-1" {
		t.Fatal("the token must be sealed at rest")
	}
	// Absent keeps; "" clears.
	delete(in["git"].(map[string]any), "token")
	in["registries"] = []map[string]any{{"host": "ghcr.io", "username": "alex"}}
	in["releaseNotes"] = map[string]any{"github": true, "githubToken": ""}
	json.Unmarshal([]byte(c.raw("PUT", "/api/v1/settings/updates", in)), &out)
	if out["git"].(map[string]any)["hasToken"] != true || out["registries"].([]any)[0].(map[string]any)["hasPassword"] != true ||
		out["releaseNotes"].(map[string]any)["hasGithubToken"] != false {
		t.Fatalf("keep/clear: %v", out)
	}
	for _, bad := range []map[string]any{
		{"windows": []map[string]any{{"days": []int{8}, "from": "03:00", "to": "06:00"}}},
		{"defaultMode": "push"},
		{"verifySeconds": 5},
		{"git": map[string]any{"url": "https://u:p@git.home.arpa", "repos": []any{}}},
	} {
		b := map[string]any{}
		for k, v := range in {
			b[k] = v
		}
		for k, v := range bad {
			b[k] = v
		}
		if resp, out := c.do("PUT", "/api/v1/settings/updates", b, true); resp.StatusCode != 400 {
			t.Errorf("%v accepted: %d %v", bad, resp.StatusCode, out)
		}
	}
}

func (c *client) raw(method, path string, body any) string {
	c.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, c.base+path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Farranest-CSRF", c.csrf)
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		c.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, out)
	}
	return string(out)
}

func TestUpdatesApplyGateForKeys(t *testing.T) {
	c, m, host := newUpdatesServer(t)
	ctx := context.Background()
	c.raw("PUT", "/api/v1/settings/updates", map[string]any{"enabled": true, "checkEveryMinutes": 360, "windows": []any{}, "minAgeDays": 0,
		"verifySeconds": 60, "deployTimeoutSeconds": 60, "defaultMode": "commit", "inPlace": true,
		"git": map[string]any{"url": "", "repos": []any{}}, "registries": []any{}, "releaseNotes": map[string]any{"github": false}})
	m.Check(ctx)
	// ^2.19 doesn't reach 3.0.0: a person widens it. Read by the AI, the major
	// no longer waits for a person on its own, but "auto: patch" doesn't take it.
	if resp, out := c.do("PUT", "/api/v1/updates/1:paperless/policy", map[string]any{"kind": "semver", "constraint": ">=2.19", "auto": "patch", "minAgeDays": 0}, true); resp.StatusCode != 200 ||
		out["state"] != "available" || out["available"].(map[string]any)["tag"] != "3.0.0" || out["history"] == nil {
		t.Fatalf("policy: %d %v", resp.StatusCode, out)
	}
	if resp, _ := c.do("PUT", "/api/v1/updates/1:paperless/policy", map[string]any{"kind": "pattern", "pattern": "("}, true); resp.StatusCode != 400 {
		t.Fatalf("bad pattern: %d", resp.StatusCode)
	}

	ro := c.newKey("lector", []string{"read"}, false)
	if st, out := c.bearer(ro, "POST", "/api/v1/updates/1:paperless/apply", map[string]any{}); st != 403 || out["required"] != "update" {
		t.Fatalf("read key: %d %v", st, out)
	}
	tok := c.newKey("hermes", []string{"read", "update"}, false)
	st, out := c.bearer(tok, "POST", "/api/v1/updates/1:paperless/apply", map[string]any{"seen": "it says it read it"})
	if st != 202 || out["approval"] == nil {
		t.Fatalf("major by a key: %d %v", st, out)
	}
	ap := out["approval"].(map[string]any)
	if s := ap["summary"].(string); !strings.Contains(s, "paperless") || !strings.Contains(s, "3.0.0") || !strings.Contains(s, "high risk") {
		t.Fatalf("summary %q", s)
	}
	if runs, _ := m.Runs(ctx, "", 10); len(runs) != 0 || !strings.HasSuffix(host.image, ":2.19") {
		t.Fatal("nothing may run before a person approves")
	}
	// Asked without a tag, the approval keeps the version the person sees,
	// not whatever is available when they approve.
	var stored string
	c.srv.Store.DB.QueryRow(`SELECT body FROM approvals WHERE id=?`, int64(ap["id"].(float64))).Scan(&stored)
	if stored != `{"tag":"3.0.0"}` { // what a key says it has seen counts for nothing
		t.Fatalf("stored body %q", stored)
	}
	resp, got := c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", int64(ap["id"].(float64))), nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("approve: %d %v", resp.StatusCode, got)
	}
	deadline := time.Now().Add(5 * time.Second)
	var run updates.Run
	for time.Now().Before(deadline) {
		runs, _ := m.Runs(ctx, "", 10)
		if len(runs) == 1 && (runs[0].State == updates.RSucceeded || runs[0].State == updates.RFailed) {
			run = runs[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if run.State != updates.RSucceeded || run.ActorKind != "apikey" || !strings.Contains(run.Actor, "approved by sam") || !strings.HasSuffix(host.image, ":3.0.0") {
		t.Fatalf("after approval: %+v %s", run, host.image)
	}
	if st, list := c.doList("GET", "/api/v1/updates/runs?container=1:paperless"); st != 200 || len(list) != 1 || list[0]["mode"] != "inplace" {
		t.Fatalf("runs: %d %v", st, list)
	}
	if resp, w := c.do("GET", "/api/v1/widgets/updates", nil, false); resp.StatusCode != 200 || w["items"] == nil {
		t.Fatalf("widget: %d %v", resp.StatusCode, w)
	}
	// Going back over a major is a version change like the way there: a key
	// gets an approval, and nothing runs until a person approves it.
	m.Check(ctx)
	st, out = c.bearer(tok, "POST", fmt.Sprintf("/api/v1/updates/runs/%d/revert", run.ID), nil)
	if st != 202 || out["approval"] == nil {
		t.Fatalf("revert by a key: %d %v", st, out)
	}
	ap = out["approval"].(map[string]any)
	if s := ap["summary"].(string); !strings.Contains(s, "paperless") || !strings.Contains(s, "2.19") {
		t.Fatalf("revert summary %q", s)
	}
	if runs, _ := m.Runs(ctx, "", 10); len(runs) != 1 || !strings.HasSuffix(host.image, ":3.0.0") {
		t.Fatalf("a revert ran before approval: %d runs, %s", len(runs), host.image)
	}
	resp, got = c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", int64(ap["id"].(float64))), nil, true)
	if resp.StatusCode != 200 || got["result"].(map[string]any)["status"] != float64(200) {
		t.Fatalf("approve revert: %d %v", resp.StatusCode, got)
	}

	r2, _ := http.Get(c.base + "/api/v1/openapi.json")
	var doc map[string]any
	json.NewDecoder(r2.Body).Decode(&doc)
	r2.Body.Close()
	checkSpec(t, doc, c.srv)
	if _, ok := doc["paths"].(map[string]any)["/api/v1/updates/{containerId}/apply"]; !ok {
		t.Fatal("openapi lacks the apply route")
	}
}

// The update tools follow the key's scopes, and their paths are real routes.
func TestUpdateToolsFollowScopes(t *testing.T) {
	m := &mcp.Server{}
	names := func(scopes ...string) map[string]bool {
		out := map[string]bool{}
		for _, ti := range m.ToolsFor(caller.Caller{Kind: "apikey", Scopes: scopes}) {
			out[ti.Name] = true
		}
		return out
	}
	ro := names("read")
	if !ro["list_updates"] || !ro["get_update"] || ro["apply_update"] || ro["revert_update"] || ro["check_updates"] {
		t.Fatalf("read: %v", ro)
	}
	up := names("read", "update")
	if !up["apply_update"] || !up["revert_update"] || up["check_updates"] {
		t.Fatalf("update: %v", up)
	}
	if !names("admin")["check_updates"] {
		t.Fatal("admin must see check_updates")
	}
}

func TestGitSettingsGitHubDefaultURL(t *testing.T) {
	c, _, _ := newUpdatesServer(t)
	put := func(git map[string]any) (int, map[string]any) {
		resp, out := c.do("PUT", "/api/v1/settings/updates", map[string]any{"enabled": true, "checkEveryMinutes": 360, "windows": []any{}, "minAgeDays": 0,
			"verifySeconds": 60, "deployTimeoutSeconds": 60, "defaultMode": "pr", "git": git, "registries": []any{}, "releaseNotes": map[string]any{"github": false}}, true)
		return resp.StatusCode, out
	}
	repos := []map[string]any{{"repo": "alex/homelab", "hostPath": "/srv/stacks", "repoPath": "stacks"}}

	if code, out := put(map[string]any{"provider": "github", "url": "", "token": "gh-pat", "repos": repos}); code != 200 ||
		out["git"].(map[string]any)["provider"] != "github" || out["git"].(map[string]any)["url"] != "https://api.github.com" {
		t.Fatalf("github without url: %d %v", code, out)
	}
	if got := c.srv.Settings.Get().Updates.Git.URL; got != "https://api.github.com" {
		t.Fatalf("stored url %q", got)
	}
	if code, _ := put(map[string]any{"provider": "github", "url": "https://u:pw@ghe.home.arpa/api/v3", "repos": repos}); code != 400 {
		t.Fatalf("credentials in the url: %d", code)
	}
	if code, _ := put(map[string]any{"provider": "gitlab", "url": "https://gl.home.arpa", "repos": repos}); code != 400 {
		t.Fatalf("unknown provider: %d", code)
	}
	// The stored GitHub token must not be sent to a Gitea host by only
	// switching the provider: the address (and so the destination) changes.
	if code, out := put(map[string]any{"provider": "gitea", "url": "https://git.home.arpa", "repos": repos}); code != 400 || out["error"] != "secret_needed" {
		t.Fatalf("provider switch without token: %d %v", code, out)
	}
	// Even with the address left as is.
	if code, out := put(map[string]any{"provider": "gitea", "url": "https://api.github.com", "repos": repos}); code != 400 || out["error"] != "secret_needed" {
		t.Fatalf("provider switch, same url: %d %v", code, out)
	}
}

// What a person reads about a stop and a database major arrives in Spanish.
func TestSpanishUpdateStops(t *testing.T) {
	c, m, host := newUpdatesServer(t)
	m.DefaultAuto, m.Newest = "none", versions.Newest
	c.raw("PUT", "/api/v1/settings/updates", map[string]any{"enabled": true, "checkEveryMinutes": 360, "windows": []any{}, "minAgeDays": 0,
		"verifySeconds": 60, "deployTimeoutSeconds": 60, "defaultMode": "commit", "inPlace": true,
		"git": map[string]any{"url": "", "repos": []any{}}, "registries": []any{}, "releaseNotes": map[string]any{"github": false}})
	read := func(image, constraint string) (en, es map[string]any) {
		host.mu.Lock()
		host.image = image
		host.mu.Unlock()
		m.Check(context.Background())
		if resp, out := c.do("PUT", "/api/v1/updates/1:paperless/policy", map[string]any{"kind": "semver", "constraint": constraint, "auto": "none", "minAgeDays": 0}, true); resp.StatusCode != 200 {
			t.Fatalf("policy: %d %v", resp.StatusCode, out)
		}
		m.Check(context.Background())
		u, _ := url.Parse(c.base)
		for _, lang := range []string{l10n.EN, l10n.ES} {
			c.hc.Jar.SetCookies(u, []*http.Cookie{{Name: l10n.CookieName, Value: lang}})
			_, out := c.do("GET", "/api/v1/updates/1:paperless", nil, false)
			en, es = es, out
		}
		return en, es
	}
	spanish := func(en, es map[string]any, path ...string) {
		t.Helper()
		var a, b any = en, es
		for _, k := range path {
			x, _ := a.(map[string]any)
			y, _ := b.(map[string]any)
			a, b = x[k], y[k]
		}
		s, _ := a.(string)
		if s == "" || b != l10n.Translate(l10n.ES, s) || b == s {
			t.Errorf("%v: %q in English, %q in Spanish", path, a, b)
		}
	}
	en, es := read("nextcloud:32.0.1-apache", "^32.0.1")
	spanish(en, es, "stop", "text")
	en, es = read("postgres:16.4", "~16")
	spanish(en, es, "beyond", "database", "why")
	spanish(en, es, "beyond", "database", "text")
}

// dbOnHost is a database whose major only its image tells, in a compose file
// of its machine. Copying its data fails, which ends the run right away.
type dbOnHost struct {
	*oneContainer
	upd.HostCompose
}

func (dbOnHost) Targets(context.Context) ([]updates.Target, error) {
	return []updates.Target{{ID: "1:db", MachineID: 1, Local: true, Name: "db", Image: "acme/db:1.0.0", Digests: []string{"acme/db@sha256:1.0.0"}, State: "running", Labels: map[string]string{
		"com.docker.compose.project": "db", "com.docker.compose.project.working_dir": "/srv/db",
		"com.docker.compose.project.config_files": "/srv/db/compose.yaml", "com.docker.compose.service": "db"}}}, nil
}

func (dbOnHost) Tags(context.Context, upd.ImageRef) ([]string, error) {
	return []string{"1.0.0", "1.0.1", "1.0.2"}, nil
}

func (dbOnHost) Resolve(_ context.Context, ref upd.ImageRef) (upd.Manifest, error) {
	major := "17"
	if ref.Tag == "1.0.0" {
		major = "16"
	}
	return upd.Manifest{Digest: "sha256:" + ref.Tag, Env: map[string]string{"PG_MAJOR": major}}, nil
}

func (dbOnHost) Locate(context.Context, int64, string, string, []string, string, string) (*upd.HostLocation, error) {
	return &upd.HostLocation{MachineID: 1, Project: "db", WorkingDir: "/srv/db", Files: []string{"/srv/db/compose.yaml"}, Path: "/srv/db/compose.yaml", Service: "db", Line: 3}, nil
}

func (dbOnHost) ReadFile(context.Context, int64, string) (*upd.RepoFile, error) {
	return &upd.RepoFile{Path: "/srv/db/compose.yaml", Content: []byte("services:\n  db:\n    image: acme/db:1.0.0\n"), SHA: "x"}, nil
}

func (dbOnHost) Snapshot(context.Context, upd.HostLocation, string, int64) (upd.Snapshot, error) {
	return upd.Snapshot{}, fmt.Errorf("no space left")
}

// The person read the warning in the request: a check before they say yes
// does not turn it away.
func TestUpdatesApprovedDatabaseMajorAfterACheck(t *testing.T) {
	c, m, host := newUpdatesServer(t)
	ctx := context.Background()
	w := dbOnHost{oneContainer: host}
	m.Inventory, m.Registry, m.Host = w, w, func() upd.HostCompose { return w }
	c.raw("PUT", "/api/v1/settings/updates", map[string]any{"enabled": true, "checkEveryMinutes": 360, "windows": []any{}, "minAgeDays": 0,
		"verifySeconds": 60, "deployTimeoutSeconds": 60, "defaultMode": "commit", "inPlace": false,
		"git": map[string]any{"url": "", "repos": []any{}}, "registries": []any{}, "releaseNotes": map[string]any{"github": false}})
	m.Check(ctx)
	tok := c.newKey("hermes", []string{"read", "update"}, false)
	st, out := c.bearer(tok, "POST", "/api/v1/updates/1:db/apply", map[string]any{"tag": "1.0.1"})
	if st != 202 {
		t.Fatalf("%d %v", st, out)
	}
	ap := out["approval"].(map[string]any)
	if s := ap["summary"].(string); !strings.Contains(s, "PostgreSQL goes from 16 to 17") {
		t.Fatalf("summary %q", s)
	}
	m.Check(ctx)
	if it, _, _ := m.Item(ctx, "1:db"); it.DatabaseFor("1.0.1") != nil {
		t.Fatal("the check was to forget it")
	}
	resp, got := c.do("POST", fmt.Sprintf("/api/v1/approvals/%d/approve", int64(ap["id"].(float64))), nil, true)
	if runs, _ := m.Runs(ctx, "", 10); resp.StatusCode != 200 || len(runs) != 1 || runs[0].To.Tag != "1.0.1" {
		t.Fatalf("approve: %d %v, runs %+v", resp.StatusCode, got, runs)
	}
	for end := time.Now().Add(5 * time.Second); !m.Idle() && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
}

// The same request on something marked as hands off keeps the version and the
// warning too.
func TestHandsOffUpdateKeepsWhatWasShown(t *testing.T) {
	c, m, host := newUpdatesServer(t)
	ctx := context.Background()
	w := dbOnHost{oneContainer: host}
	m.Inventory, m.Registry, m.Host = w, w, func() upd.HostCompose { return w }
	c.raw("PUT", "/api/v1/settings/updates", map[string]any{"enabled": true, "checkEveryMinutes": 360, "windows": []any{}, "minAgeDays": 0,
		"verifySeconds": 60, "deployTimeoutSeconds": 60, "defaultMode": "commit", "inPlace": false,
		"git": map[string]any{"url": "", "repos": []any{}}, "registries": []any{}, "releaseNotes": map[string]any{"github": false}})
	m.Check(ctx)
	// Asked for once, the warning about its database is known.
	key := c.newKey("hermes", []string{"read", "update"}, false)
	c.bearer(key, "POST", "/api/v1/updates/1:db/apply", map[string]any{"tag": "1.0.1"})
	c.srv.HandsOff = &handsoff.Marks{DB: c.srv.Store.DB}
	if _, err := c.srv.Store.DB.Exec(`INSERT INTO hands_off(kind,ref,at,by) VALUES('container','1:db',0,'sam')`); err != nil {
		t.Fatal(err)
	}
	st, out := c.bearer(key, "POST", "/api/v1/updates/1:db/apply", map[string]any{"tag": "1.0.1"})
	if st != 202 {
		t.Fatalf("%d %v", st, out)
	}
	var body, detail string
	c.srv.Store.DB.QueryRow(`SELECT body,detail FROM approvals ORDER BY id DESC LIMIT 1`).Scan(&body, &detail)
	if !strings.Contains(body, `"tag":"1.0.1"`) || !strings.Contains(body, `"seen":"`) || !strings.Contains(detail, "hands off") {
		t.Fatalf("stored %s, detail %q", body, detail)
	}
}
