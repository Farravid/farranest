package demo

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/ai"
	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/upd"
)

// Phase 5 demo: a registry, release notes, a git host with alex/homelab
// (/srv/stacks → stacks/) and the in-place updater, all pretended. A commit
// "deploys" a few seconds later by changing atlas's container, like a push
// would. Nothing leaves the machine.

func demoDigest(seed string) string {
	h := sha256.Sum256([]byte(seed))
	return "sha256:" + hex.EncodeToString(h[:])
}

// imageDigest is the digest the registry gives a tag the demo doesn't list.
func imageDigest(image string) string {
	r, err := upd.ParseImageRef(image)
	if err != nil {
		return demoDigest(image)
	}
	if r.Digest != "" {
		return r.Digest
	}
	return demoDigest(r.Name() + ":" + r.Tag)
}

func repoOf(image string) string {
	r, err := upd.ParseImageRef(image)
	if err != nil {
		return image
	}
	return r.Name()
}

type demoTag struct {
	tag    string
	age    time.Duration
	digest string // "" = imageDigest(name:tag)
}

// UpdatesWorld is the pretend outside world of the updates demo.
type UpdatesWorld struct {
	mu      sync.Mutex
	start   time.Time
	tags    map[string][]demoTag // image name (ImageRef.Name) → tags
	limited map[string]bool      // image names whose registry answers 429
	changes map[string]demoChange
	prs     map[int]time.Time // PR number → when it merges by itself
	nextPR  int
	// Phase 6: files changed by merged fixes, a fix PR's files and what they
	// replaced, and merge commit → files before (to restore).
	files    map[string]string
	prFiles  map[int][]upd.RepoFile
	prBefore map[int]map[string]string
	history  map[string]map[string]string
	// DeployDelay is how long the pretend CI takes after a commit.
	DeployDelay time.Duration
}

type demoChange struct {
	container, from, to string
	path                string // the compose, to keep a fixed file in step
}

// NewUpdatesWorld builds the scenario of the updates page (same as preview.ts).
func NewUpdatesWorld(now time.Time) *UpdatesWorld {
	day := 24 * time.Hour
	return &UpdatesWorld{start: now, nextPR: 17, DeployDelay: 8 * time.Second, changes: map[string]demoChange{}, prs: map[int]time.Time{},
		files: map[string]string{}, prFiles: map[int][]upd.RepoFile{}, prBefore: map[int]map[string]string{}, history: map[string]map[string]string{},
		limited: map[string]bool{"grafana/grafana": true},
		tags: map[string][]demoTag{
			"jellyfin/jellyfin":                          {{"latest", 4 * day, demoDigest("jellyfin-new")}, {"10.11.2", 20 * day, ""}, {"10.11.3", 4 * day, ""}},
			"ghcr.io/immich-app/immich-server":           {{"v2.2.3", 30 * day, ""}, {"v2.3.0", 9 * day, ""}, {"v2.3.1", 6 * day, ""}},
			"postgres":                                   {{"16.4", 90 * day, ""}, {"16.6", 12 * day, ""}, {"17.2", 12 * day, ""}},
			"lscr.io/linuxserver/radarr":                 {{"6.0.4", 25 * day, ""}, {"6.0.5", 26 * time.Hour, ""}},
			"ghcr.io/paperless-ngx/paperless-ngx":        {{"2.19", 60 * day, ""}, {"3.0.0", 8 * day, ""}},
			"nextcloud":                                  {{"32.0.1-apache", 30 * day, ""}, {"32.0.2-apache", 5 * day, ""}, {"32.0.2-fpm", 5 * day, ""}, {"33.0.1-apache", 15 * day, ""}, {"34.0.0-apache", 8 * day, ""}},
			"vaultwarden/server":                         {{"1.34.2", 20 * day, ""}, {"1.34.3", 9 * day, ""}},
			"lscr.io/linuxserver/sonarr":                 {{"4.0.16", 30 * day, ""}, {"4.0.17", 10 * day, ""}},
			"ghcr.io/immich-app/immich-machine-learning": {{"v2.2.3", 30 * day, ""}},
			// forgejo:13 follows its digest; 14 is out, past what 13 reaches.
			"codeberg.org/forgejo/forgejo": {{"13", 20 * day, ""}, {"13.0.3", 20 * day, ""}, {"14", 6 * day, ""}, {"14.0.1", 6 * day, ""}},
		}}
}

func (w *UpdatesWorld) lookup(ref upd.ImageRef) []demoTag {
	if t, ok := w.tags[ref.Name()]; ok {
		return t
	}
	return []demoTag{{ref.Tag, 40 * 24 * time.Hour, ""}}
}

// Tags implements upd.Registry.
func (w *UpdatesWorld) Tags(_ context.Context, ref upd.ImageRef) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.limited[ref.Name()] {
		return nil, &upd.RateLimitedError{Registry: ref.Registry, RetryAfter: time.Now().Add(40 * time.Minute)}
	}
	var out []string
	for _, t := range w.lookup(ref) {
		out = append(out, t.tag)
	}
	return out, nil
}

// Resolve implements upd.Registry.
func (w *UpdatesWorld) Resolve(_ context.Context, ref upd.ImageRef) (upd.Manifest, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.limited[ref.Name()] {
		return upd.Manifest{}, &upd.RateLimitedError{Registry: ref.Registry, RetryAfter: time.Now().Add(40 * time.Minute)}
	}
	for _, t := range w.lookup(ref) {
		if t.tag == ref.Tag {
			d := t.digest
			if d == "" {
				d = demoDigest(ref.Name() + ":" + t.tag)
			}
			return upd.Manifest{Digest: d, Created: w.start.Add(-t.age), Labels: map[string]string{"org.opencontainers.image.source": "https://github.com/" + strings.TrimPrefix(ref.Name(), "ghcr.io/")}}, nil
		}
	}
	return upd.Manifest{}, fmt.Errorf("%s: the registry has no tag %s", ref.Name(), ref.Tag)
}

var demoNotes = map[string]upd.ReleaseNotes{
	"v2.3.1": {URL: "https://github.com/immich-app/immich/releases/tag/v2.3.1", Title: "v2.3.1", Source: "github"},
	"3.0.0":  {URL: "https://github.com/paperless-ngx/paperless-ngx/releases/tag/v3.0.0", Title: "v3.0.0", Source: "github"},
	"16.6":   {URL: "https://www.postgresql.org/docs/release/16.6/", Title: "PostgreSQL 16.6", Source: "github"},
	"6.0.5":  {URL: "https://github.com/Radarr/Radarr/releases/tag/v6.0.5", Title: "6.0.5", Source: "github"},
	"4.0.17": {URL: "https://github.com/Sonarr/Sonarr/releases/tag/v4.0.17", Title: "4.0.17", Source: "github"},
}

// Notes implements upd.NotesFetcher.
func (w *UpdatesWorld) Notes(_ context.Context, _, tag string) (*upd.ReleaseNotes, error) {
	if n, ok := demoNotes[tag]; ok {
		return &n, nil
	}
	return nil, nil
}

// Assess implements upd.Assessor: what the AI said for the two that need a
// person, the heuristic for the rest.
func (w *UpdatesWorld) Assess(_ context.Context, image string, from, to upd.Candidate, notes *upd.ReleaseNotes) (upd.Assessment, error) {
	switch {
	case strings.Contains(image, "immich-server") && to.Tag == "v2.3.1":
		return upd.Assessment{Summary: "Improves smart search and the video player. Includes a database migration that runs by itself on start (it can take a few minutes with large libraries).",
			Risk: "medium", Breaking: []string{}, Migrations: []string{"Reindex of the search table (automatic on start)"}, NewEnv: []string{"IMMICH_SEARCH_LIMIT"}, By: "ai"}, nil
	case strings.Contains(image, "paperless") && to.Tag == "3.0.0":
		return upd.Assessment{Summary: "Major version: changes the format of the mail settings and removes the v1 documents API. The mail rules need a review after updating.",
			Risk: "high", Breaking: []string{"The v1 API is removed (/api/documents/ without a version)", "Mail rules move to a new format"},
			Migrations: []string{"Database migration from 2.19 to 3.0"}, NewEnv: []string{"PAPERLESS_EMAIL_TASK_CRON"}, By: "ai"}, nil
	case strings.Contains(image, "radarr") && to.Tag == "6.0.5":
		return upd.Assessment{Summary: "Fixes list imports and a failure with slow indexers.", Risk: "low", Breaking: []string{}, Migrations: []string{}, NewEnv: []string{}, By: "ai"}, nil
	case strings.Contains(image, "postgres") && to.Tag == "16.6":
		a := ai.Heuristic(image, from, to, nil)
		a.Summary = "16.4 → 16.6: maintenance releases of PostgreSQL 16 (security and stability fixes, same data format). It is a database: Farranest does not update it by itself beyond a patch."
		return a, nil
	}
	return ai.Heuristic(image, from, to, notes), nil
}

// --- Git host ---

func demoLine(service string) int { return 4 + int(demoDigest(service)[8])%30 }

// Locate implements upd.GitOps for the composes under /srv/stacks.
func (w *UpdatesWorld) Locate(_ context.Context, wd string, files []string, service, image string) (*upd.Location, error) {
	rel, ok := strings.CutPrefix(wd, "/srv/stacks/")
	if !ok || rel == "" {
		return nil, nil
	}
	return &upd.Location{Repo: "alex/homelab", Branch: "main", Path: "stacks/" + rel + "/compose.yaml", Service: service, Line: demoLine(service)}, nil
}

func commitSHA(seed string) string {
	return strings.TrimPrefix(demoDigest(seed+time.Now().String()), "sha256:")[:40]
}

const gitRepo = "https://git.home.arpa/alex/homelab"

// ChangeImage implements upd.GitOps: a commit (or PR) that the pretend CI
// deploys DeployDelay later.
func (w *UpdatesWorld) ChangeImage(_ context.Context, loc upd.Location, from, to upd.ImageRef, msg, mode string) (upd.Change, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.retag(loc.Path, loc.Service, to.Tag)
	ch := upd.Change{Mode: mode, Repo: loc.Repo, Branch: loc.Branch}
	if mode == "pr" {
		ch.PRNumber = w.nextPR
		ch.PRURL = fmt.Sprintf("%s/pulls/%d", gitRepo, ch.PRNumber)
		w.nextPR++
		w.prs[ch.PRNumber] = time.Now().Add(45 * time.Second)
		w.changes[fmt.Sprint(ch.PRNumber)] = demoChange{loc.Service, from.Tag, to.Tag, loc.Path}
		return ch, nil
	}
	ch.CommitSHA = commitSHA(msg)
	ch.CommitURL = gitRepo + "/commit/" + ch.CommitSHA
	if mode == "pr_automerge" {
		ch.PRNumber = w.nextPR
		ch.PRURL = fmt.Sprintf("%s/pulls/%d", gitRepo, ch.PRNumber)
		w.nextPR++
	}
	w.changes[ch.CommitSHA] = demoChange{loc.Service, from.Tag, to.Tag, loc.Path}
	w.deploy(loc.Service, to.Tag)
	return ch, nil
}

// deploy is the push reaching atlas: the container is recreated with tag.
func (w *UpdatesWorld) deploy(name, tag string) {
	time.AfterFunc(w.DeployDelay, func() {
		h := demoHost
		if h == nil {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if c := h.find(name); c != nil {
			r, err := upd.ParseImageRef(c.image)
			if err != nil {
				return
			}
			r.Tag, r.Digest = tag, ""
			c.image = r.String()
			c.digest = imageDigest(c.image)
			if d, ok := w.digestFor(r); ok {
				c.digest = d
			}
			c.state, c.startedAt = "running", time.Now()
		}
	})
}

func (w *UpdatesWorld) digestFor(r upd.ImageRef) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, t := range w.lookup(r) {
		if t.tag == r.Tag && t.digest != "" {
			return t.digest, true
		}
	}
	return "", false
}

// Status implements upd.GitOps: demo PRs merge by themselves after 45 s.
func (w *UpdatesWorld) Status(_ context.Context, ch upd.Change) (upd.ChangeStatus, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ch.PRNumber == 0 || ch.CommitSHA != "" {
		return upd.ChangeStatus{Merged: true, CommitSHA: ch.CommitSHA}, nil
	}
	at, ok := w.prs[ch.PRNumber]
	if !ok || time.Now().Before(at) {
		return upd.ChangeStatus{}, nil
	}
	sha := commitSHA(fmt.Sprint(ch.PRNumber))
	if c, ok := w.changes[fmt.Sprint(ch.PRNumber)]; ok {
		delete(w.changes, fmt.Sprint(ch.PRNumber))
		w.changes[sha] = c
		w.deploy(c.container, c.to)
	}
	w.mergeFiles(ch.PRNumber, sha)
	delete(w.prs, ch.PRNumber)
	return upd.ChangeStatus{Merged: true, CommitSHA: sha}, nil
}

// Revert implements upd.GitOps.
func (w *UpdatesWorld) Revert(_ context.Context, ch upd.Change, msg string) (upd.Change, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c, ok := w.changes[ch.CommitSHA]
	if !ok {
		return upd.Change{}, fmt.Errorf("commit %s not found", ch.CommitSHA)
	}
	sha := commitSHA("revert " + ch.CommitSHA)
	w.retag(c.path, c.container, c.from)
	w.changes[sha] = demoChange{c.container, c.to, c.from, c.path}
	w.deploy(c.container, c.from)
	return upd.Change{Mode: "commit", Repo: ch.Repo, Branch: ch.Branch, CommitSHA: sha, CommitURL: gitRepo + "/commit/" + sha}, nil
}

// --- in place (the updater socket proxy) ---

// Pull implements upd.InPlace.
func (w *UpdatesWorld) Pull(ctx context.Context, ref upd.ImageRef) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(3 * time.Second):
	}
	return demoDigest("image " + ref.String()), nil
}

// Recreate implements upd.InPlace.
func (w *UpdatesWorld) Recreate(_ context.Context, name string, ref upd.ImageRef) (string, string, error) {
	h := demoHost
	if h == nil {
		return "", "", fmt.Errorf("no demo Docker")
	}
	d, _ := w.digestFor(ref)
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.find(name)
	if c == nil {
		return "", "", fmt.Errorf("container %s does not exist", name)
	}
	old := c.digest
	if d == "" {
		d = imageDigest(ref.String())
	}
	c.digest, c.startedAt, c.state = d, time.Now(), "running"
	return commitSHA(name)[:12], old, nil
}

// Rollback implements upd.InPlace.
func (w *UpdatesWorld) Rollback(_ context.Context, name, oldImageID string) (string, error) {
	h := demoHost
	if h == nil {
		return "", fmt.Errorf("no demo Docker")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.find(name); c != nil {
		c.digest, c.startedAt = oldImageID, time.Now()
	}
	return commitSHA(name)[:12], nil
}

// Recover implements upd.InPlace: a demo's Recreate is never cut halfway.
func (w *UpdatesWorld) Recover(context.Context, string, time.Time) (upd.Recovery, error) {
	return upd.Recovery{}, nil
}

// Cleanup removes the kept old image after a good update.
func (w *UpdatesWorld) Cleanup(context.Context, string) error { return nil }

// --- history and policies ---

// SeedUpdates leaves two past updates (one good, one undone by a commit) and
// the person's choices for immich-server (backup before) and paperless
// (majors too, with approval). Only on an empty history.
func SeedUpdates(ctx context.Context, db *sql.DB, atlas int64, now time.Time) error {
	var n int
	db.QueryRowContext(ctx, `SELECT count(*) FROM update_runs`).Scan(&n)
	if n > 0 {
		return nil
	}
	id := func(name string) string { return fmt.Sprintf("%d:%s", atlas, name) }
	strat, _ := json.Marshal(upd.Strategy{Kind: "semver", Constraint: ">=2.19", Auto: "patch", MinAgeDays: 3, Source: "person"})
	db.ExecContext(ctx, `INSERT OR IGNORE INTO update_policies(container_id,strategy) VALUES(?,?)`, id("paperless"), string(strat))
	db.ExecContext(ctx, `INSERT OR IGNORE INTO hands_off(kind,ref,at,by) VALUES('container',?,?,'sam')`, id("vaultwarden"), now.Add(-12*24*time.Hour).UnixMilli())

	at := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	ncSHA, ncRev, vwSHA := "a3f9c1e2b7d04f6a9c1e2b7d04f6a9c1e2b7d04f", "e81d0b4c9a2f37e18d0b4c9a2f37e18d0b4c9a2f", "5c27e90d1a8b46c35e90d1a8b46c35e90d1a8b46"
	runs := []struct {
		container, state string
		started          time.Duration
		data             map[string]any
	}{
		{"vaultwarden", "succeeded", 48 * time.Hour, map[string]any{
			"name": "vaultwarden", "from": map[string]string{"tag": "1.34.2", "digest": demoDigest("vaultwarden/server:1.34.2")},
			"to": map[string]string{"tag": "1.34.3", "digest": demoDigest("vaultwarden/server:1.34.3")}, "mode": "commit", "actor": "system", "actorKind": "system",
			"endedAt": at(48*time.Hour - 13*time.Minute), "notesUrl": "https://github.com/dani-garcia/vaultwarden/releases/tag/1.34.3",
			"assessment": map[string]any{"summary": "Fixes passkey sign-in on Firefox.", "risk": "low", "breaking": []string{}, "migrations": []string{}, "newEnv": []string{}, "by": "ai"},
			"commit":     map[string]string{"sha": vwSHA, "url": gitRepo + "/commit/" + vwSHA}, "verifySeconds": 600,
			"steps": []map[string]any{
				{"name": "maintenance", "status": "ok", "at": at(48 * time.Hour), "message": "Window 31 opened"},
				{"name": "commit", "status": "ok", "at": at(48*time.Hour - 3*time.Second), "message": "Commit 5c27e90 on main (stacks/infra/compose.yaml:12)"},
				{"name": "deploy", "status": "ok", "at": at(48*time.Hour - 70*time.Second), "message": "Running with 1.34.3"},
				{"name": "verify", "status": "ok", "at": at(48*time.Hour - 11*time.Minute), "message": "Healthy, monitors running and no new errors in the logs"},
				{"name": "notify", "status": "ok", "at": at(48*time.Hour - 13*time.Minute), "message": "Notice sent through the notification channels"},
			}}},
		{"nextcloud", "reverted", 20 * time.Hour, map[string]any{
			"name": "nextcloud", "from": map[string]string{"tag": "32.0.1-apache", "digest": demoDigest("nextcloud:32.0.1-apache")},
			"to": map[string]string{"tag": "32.0.2-apache", "digest": demoDigest("nextcloud:32.0.2-apache")}, "mode": "commit", "actor": "system", "actorKind": "system",
			"endedAt":    at(20*time.Hour - 24*time.Minute),
			"assessment": map[string]any{"summary": "Patch: 32.0.1-apache → 32.0.2-apache. No release notes: it is judged by the type of change only.", "risk": "low", "breaking": []string{}, "migrations": []string{}, "newEnv": []string{}, "by": "heuristic"},
			"commit":     map[string]string{"sha": ncSHA, "url": gitRepo + "/commit/" + ncSHA}, "revertCommit": map[string]string{"sha": ncRev, "url": gitRepo + "/commit/" + ncRev},
			"verifySeconds": 600,
			"steps": []map[string]any{
				{"name": "maintenance", "status": "ok", "at": at(20 * time.Hour), "message": "Window 32 opened"},
				{"name": "commit", "status": "ok", "at": at(20*time.Hour - 4*time.Second), "message": "Commit a3f9c1e on main (stacks/files/compose.yaml:9)"},
				{"name": "deploy", "status": "ok", "at": at(20*time.Hour - 95*time.Second), "message": "Running with 32.0.2-apache"},
				{"name": "verify", "status": "failed", "at": at(20*time.Hour - 18*time.Minute), "message": "New errors in the logs: 3.8 per minute (before 0.1)"},
				{"name": "revert", "status": "ok", "at": at(20*time.Hour - 21*time.Minute), "message": "Back to 32.0.1-apache"},
				{"name": "notify", "status": "ok", "at": at(20*time.Hour - 24*time.Minute), "message": "Notice sent through the notification channels"},
			},
			"diagnosis": "New errors in the logs: 3.8 per minute (before 0.1). 'PHP Fatal error: Class OCA\\Text\\… not found'. A commit that undoes the change was made (e81d0b4)."}},
	}
	for _, r := range runs {
		r.data["containerId"] = id(r.container)
		r.data["state"] = r.state
		r.data["startedAt"] = at(r.started)
		res, err := db.ExecContext(ctx, `INSERT INTO update_runs(container_id,state,started_at,data) VALUES(?,?,?,'{}')`, id(r.container), r.state, now.Add(-r.started).UnixMilli())
		if err != nil {
			return err
		}
		rid, _ := res.LastInsertId()
		r.data["id"] = rid
		b, _ := json.Marshal(r.data)
		db.ExecContext(ctx, `UPDATE update_runs SET data=? WHERE id=?`, string(b), rid)
	}
	return nil
}

// --- phase 6: the update assistant ---

// retag keeps a file a fix changed in step with a later image change
// (w.mu held). Files never touched by a fix are rendered from the containers.
func (w *UpdatesWorld) retag(p, service, tag string) {
	c, ok := w.files[p]
	if !ok {
		return
	}
	var doc struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal([]byte(c), &doc) != nil {
		return
	}
	cur, err := upd.ParseImageRef(doc.Services[service].Image)
	if err != nil {
		return
	}
	next := cur
	next.Tag, next.Digest = tag, ""
	if out, _, err := gitops.EditImageLine([]byte(c), service, cur, next); err == nil {
		w.files[p] = string(out)
	}
}

// demoFiles are the files of alex/homelab the demo knows: each project's
// compose (rendered from atlas's containers) and the .env of "files".
type demoContainer struct{ name, image, port string }

func projectContainers(project string) []demoContainer {
	h := demoHost
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []demoContainer
	for _, c := range h.cs {
		if c.project == project {
			p := ""
			if len(c.ports) > 0 {
				p = strings.TrimSuffix(c.ports[0], "/tcp")
			}
			out = append(out, demoContainer{c.name, c.image, p})
		}
	}
	return out
}

func renderCompose(project string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Stack %q: deployed on every push to main.\nservices:\n", project)
	for _, c := range projectContainers(project) {
		fmt.Fprintf(&b, "  %s:\n    image: %s\n    container_name: %s\n    restart: unless-stopped\n", c.name, c.image, c.name)
		if c.name == "nextcloud" {
			b.WriteString("    env_file: .env\n    environment:\n      POSTGRES_HOST: db.home.arpa\n      POSTGRES_DB: nextcloud\n" +
				"      POSTGRES_PASSWORD: ${NEXTCLOUD_DB_PASSWORD}\n      NEXTCLOUD_TRUSTED_DOMAINS: cloud.home.arpa\n      OVERWRITEPROTOCOL: https\n" +
				"    volumes:\n      - /srv/data/nextcloud:/var/www/html\n    ports:\n      - \"8081:80\"\n" +
				"    healthcheck:\n      test: [\"CMD\", \"curl\", \"-fsS\", \"http://localhost/status.php\"]\n      interval: 30s\n      start_period: 30s\n")
			continue
		}
		if c.port != "" {
			fmt.Fprintf(&b, "    ports:\n      - \"%s:%s\"\n", c.port, c.port)
		}
		fmt.Fprintf(&b, "    volumes:\n      - /srv/data/%s:/config\n", c.name)
	}
	return b.String()
}

// Pretend secrets: they must show up as ‹hidden› everywhere outside Farranest.
const filesEnv = "# Secrets of the \"files\" stack (private repo)\nNEXTCLOUD_DB_PASSWORD=Tromba-Azul-1977\nNEXTCLOUD_ADMIN_USER=alex\n" +
	"NEXTCLOUD_ADMIN_PASSWORD=Farranest-demo-2026\nPAPERLESS_SECRET_KEY=8f2c1e9a7b3d4f60a1c2e3d4b5a69788\nPHP_MEMORY_LIMIT=512M\n"

// fileNow is a file as it is on main now: what a merged fix left, or the
// rendered template.
func (w *UpdatesWorld) fileNow(p string) (string, bool) {
	w.mu.Lock()
	c, ok := w.files[p]
	w.mu.Unlock()
	if ok {
		return c, true
	}
	if p == "stacks/files/.env" {
		return filesEnv, true
	}
	if rest, ok := strings.CutPrefix(p, "stacks/"); ok {
		if proj, ok := strings.CutSuffix(rest, "/compose.yaml"); ok && !strings.Contains(proj, "/") && len(projectContainers(proj)) > 0 {
			return renderCompose(proj), true
		}
	}
	return "", false
}

func blobOf(content string) string {
	return strings.TrimPrefix(demoDigest("blob "+content), "sha256:")[:40]
}

// ReadFile implements upd.FixGit.
func (w *UpdatesWorld) ReadFile(_ context.Context, _, _, p string) (*upd.RepoFile, error) {
	c, ok := w.fileNow(p)
	if !ok {
		return nil, nil
	}
	return &upd.RepoFile{Path: p, Content: []byte(c), SHA: blobOf(c)}, nil
}

// changedService finds, in a compose, the service whose image differs from
// the container's: that is what the PR deploys.
func changedService(compose string) (demoChange, bool) {
	var doc struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal([]byte(compose), &doc) != nil {
		return demoChange{}, false
	}
	for name, s := range doc.Services {
		for _, c := range projectContainersOf(name) {
			want, err1 := upd.ParseImageRef(s.Image)
			cur, err2 := upd.ParseImageRef(c.image)
			if err1 == nil && err2 == nil && want.Tag != cur.Tag {
				return demoChange{container: name, from: cur.Tag, to: want.Tag}, true
			}
		}
	}
	return demoChange{}, false
}

func projectContainersOf(name string) []demoContainer {
	h := demoHost
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.find(name); c != nil {
		return []demoContainer{{c.name, c.image, ""}}
	}
	return nil
}

// ProposeFiles implements upd.FixGit: a PR that merges by itself 45 s
// later, like the demo's other PRs.
func (w *UpdatesWorld) ProposeFiles(_ context.Context, repo, base, hint string, files []upd.RepoFile, title, body string) (upd.Change, error) {
	before := map[string]string{}
	var ch demoChange
	for _, f := range files {
		c, _ := w.fileNow(f.Path)
		if blobOf(c) != f.SHA {
			return upd.Change{}, fmt.Errorf("The git server answered 409: %s has changed", f.Path)
		}
		before[f.Path] = c
		if strings.HasSuffix(f.Path, "compose.yaml") {
			if dc, ok := changedService(string(f.Content)); ok {
				ch = dc
				ch.path = f.Path
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.nextPR
	w.nextPR++
	w.prs[n] = time.Now().Add(45 * time.Second)
	w.changes[fmt.Sprint(n)] = ch
	w.prFiles[n] = files
	w.prBefore[n] = before
	return upd.Change{Mode: "pr", Repo: repo, Branch: base, PRNumber: n, PRURL: fmt.Sprintf("%s/pulls/%d", gitRepo, n), BaseSHA: commitSHA("base " + hint)}, nil
}

// mergeFiles is a fix PR reaching main (called by Status with w.mu held).
func (w *UpdatesWorld) mergeFiles(pr int, sha string) {
	files, ok := w.prFiles[pr]
	if !ok {
		return
	}
	for _, f := range files {
		w.files[f.Path] = string(f.Content)
	}
	w.history[sha] = w.prBefore[pr]
	delete(w.prFiles, pr)
	delete(w.prBefore, pr)
}

// RestoreFiles implements upd.FixGit.
func (w *UpdatesWorld) RestoreFiles(_ context.Context, ch upd.Change, expect map[string]string, msg string) (upd.Change, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	before, ok := w.history[ch.CommitSHA]
	if !ok {
		return upd.Change{}, fmt.Errorf("commit %s not found", ch.CommitSHA)
	}
	for p := range expect {
		if b, ok := before[p]; ok {
			w.files[p] = b
		}
	}
	sha := commitSHA("restore " + ch.CommitSHA)
	if c, ok := w.changes[ch.CommitSHA]; ok {
		w.changes[sha] = demoChange{c.container, c.to, c.from, c.path}
		w.deploy(c.container, c.from)
	}
	return upd.Change{Mode: "commit", Repo: ch.Repo, Branch: ch.Branch, CommitSHA: sha, CommitURL: gitRepo + "/commit/" + sha}, nil
}

// ProposeFix implements upd.Fixer: what a local model would answer for
// nextcloud's failed update (the secrets it gets are masked like the real
// one's).
func (w *UpdatesWorld) ProposeFix(ctx context.Context, r upd.FixRequest) (upd.FixAnswer, error) {
	select {
	case <-ctx.Done():
		return upd.FixAnswer{}, ctx.Err()
	case <-time.After(2 * time.Second):
	}
	if r.Service != "nextcloud" {
		return upd.FixAnswer{Explanation: "I see no clear cause of the failure in the logs or in the compose file: I propose no changes. Check the container's logs around the time of the update.",
			Confidence: "low", Edits: []upd.FixEdit{}, Env: []upd.FixEnv{}, Model: "qwen2.5:14b"}, nil
	}
	return upd.FixAnswer{
		Explanation: "Nextcloud 32.0.2 ships a new version of the Text app, but the volume keeps the old one and PHP can't find its classes ('Class OCA\\Text\\… not found'). " +
			"The official image updates the bundled apps and runs the migration on start if you ask for it with NEXTCLOUD_UPDATE=1. " +
			"The migration takes longer than the healthcheck's grace period, so start_period also goes up to 5 minutes, so that it isn't taken for down while it migrates.",
		Confidence: "medium",
		Edits:      []upd.FixEdit{{File: "stacks/files/compose.yaml", Find: "      start_period: 30s", Replace: "      start_period: 5m"}},
		Env:        []upd.FixEnv{{File: "stacks/files/.env", Key: "NEXTCLOUD_UPDATE", Value: "1"}},
		Model:      "qwen2.5:14b",
	}, nil
}
