package configfile

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

type sink struct{}

func (sink) Send(notify.Notification) {}

type fixture struct {
	*Service
	t    *testing.T
	dir  string // of the database
	sent []notify.Notification
	log  *strings.Builder
}

// start opens a Farranest over dir, as after a restart when dir has one, and
// lets it look at the file twice.
func start(t *testing.T, dir, path string) *fixture {
	t.Helper()
	fx := open(t, dir, path)
	if path != "" {
		fx.Check(context.Background())
	}
	return fx
}

// open stops after the first look.
func open(t *testing.T, dir, path string) *fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); st.Close() })
	var key [32]byte
	key[3] = 1
	box, _ := secrets.New(secrets.Keys{Seal: key})
	set, err := settings.Load(ctx, st, box, "tcp://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	fx := &fixture{t: t, dir: dir, log: &strings.Builder{}}
	hub := events.NewHub()
	eng := &uptime.Engine{DB: st.DB, Hub: hub, Notifier: sink{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PublicURL: func() string { return "" },
		Seal: set.Seal, Reveal: set.Reveal, Probe: func(ctx context.Context, _ uptime.Config) uptime.Observation {
			<-ctx.Done() // the tests say when a check ends
			return uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeInconclusive}
		}}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	fx.Service = &Service{Path: path, Store: st, Engine: eng, Settings: set, Audit: audit.New(st.DB, hub), Hub: hub,
		Log:    slog.New(slog.NewTextHandler(fx.log, nil)),
		Notify: func(n notify.Notification) { fx.sent = append(fx.sent, n) },
		Machines: func() []Machine {
			return []Machine{{ID: 7, MonitorID: 70, Name: "atlas"}, {ID: 8, Name: "hub", Local: true}}
		}}
	if err := fx.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return fx
}

func fileWith(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "farranest.yaml")
	write(t, p, body)
	return p
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// change writes the file and lets it be read twice, as the poll does.
func (fx *fixture) change(body string) {
	fx.t.Helper()
	write(fx.t, fx.Path, body)
	fx.Check(context.Background())
	fx.Check(context.Background())
}

func (fx *fixture) view(key string) uptime.View {
	fx.t.Helper()
	for _, v := range fx.Engine.Views() {
		if v.ConfigKey == key {
			return v
		}
	}
	fx.t.Fatalf("no monitor has the key %q; status %+v", key, fx.Status())
	return uptime.View{}
}

func (fx *fixture) ok() {
	fx.t.Helper()
	if st := fx.Status(); st.State != "ok" {
		fx.t.Fatalf("status %+v", st)
	}
}

const two = `version: 1
monitors:
  blog: {name: Blog, type: http, target: https://blog.example.com, dependsOn: router}
  router: {name: Router, type: ping, target: 192.0.2.1}
`

func TestApplyKeepsIdentity(t *testing.T) {
	fx := start(t, t.TempDir(), fileWith(t, two))
	fx.ok()
	blog, router := fx.view("blog"), fx.view("router")
	if !slices.Equal(blog.ParentIDs, []int64{router.ID}) {
		t.Errorf("parents %v, router %d", blog.ParentIDs, router.ID)
	}
	// One reading is not enough: the file may be half written.
	write(t, fx.Path, strings.ReplaceAll(two, "name: Blog", "name: Journal"))
	fx.Check(context.Background())
	if fx.view("blog").Name != "Blog" {
		t.Error("applied after one reading")
	}
	fx.change(strings.NewReplacer("name: Blog", "name: Journal", "blog.example.com", "journal.example.com").Replace(two))
	fx.ok()
	if v := fx.view("blog"); v.ID != blog.ID || v.Name != "Journal" || v.Target != "https://journal.example.com" {
		t.Errorf("%+v", v)
	}
	if v := fx.view("router"); v.ID != router.ID {
		t.Error("the router changed")
	}
}

func TestOpenIncidentSurvivesAnApply(t *testing.T) {
	fx := start(t, t.TempDir(), fileWith(t, two))
	id := fx.view("router").ID
	for range 3 {
		fx.Engine.Apply(id, uptime.Observation{At: time.Now(), Outcome: uptime.OutcomeFail, Message: "no answer"})
	}
	open := func() (n int) {
		fx.Store.DB.QueryRow(`SELECT count(*) FROM incidents WHERE monitor_id=? AND ended_at IS NULL`, id).Scan(&n)
		return n
	}
	if open() != 1 {
		t.Fatal("no incident")
	}
	fx.change(strings.ReplaceAll(two, "name: Router", "name: Gateway"))
	if v := fx.view("router"); v.Name != "Gateway" || v.Status != uptime.StatusDown || open() != 1 {
		t.Errorf("status %s, open incidents %d", v.Status, open())
	}
	fx.change("version: 1\nmonitors: {}\n")
	if open() != 0 {
		t.Error("the incident of a retired monitor stays open")
	}
}

func TestInvalidFileChangesNothing(t *testing.T) {
	fx := start(t, t.TempDir(), fileWith(t, two))
	before := fx.view("blog")
	for name, body := range map[string]string{
		"empty": "", "syntax": "version: 1\nmonitors: [", "one bad entry": strings.ReplaceAll(two, "type: ping", "type: pong"),
		"no monitors section": "version: 1\n", "unknown machine": strings.ReplaceAll(two, "dependsOn: router", "dependsOn: \"machine:nope\""),
	} {
		fx.sent = nil
		fx.change(strings.ReplaceAll(body, "name: Blog", "name: Other"))
		if st := fx.Status(); st.State != "error" || len(st.Problems) == 0 || st.Monitors != 2 {
			t.Errorf("%s: %+v", name, st)
		}
		if len(fx.sent) != 1 {
			t.Errorf("%s: %d notices", name, len(fx.sent))
		}
		if n := fx.sent[0]; l10n.Translate("es", n.Title) == n.Title || !strings.HasPrefix(l10n.Translate("es", "Line 3: "+fx.Status().Problems[0].Message), "Línea 3: ") { // spanish:ok, the translation is what is tested
			t.Errorf("%s: not in Spanish: %+v", name, n)
		}
		fx.Check(context.Background())
		if len(fx.sent) != 1 {
			t.Errorf("%s: told twice", name)
		}
	}
	os.Remove(fx.Path)
	fx.Check(context.Background())
	fx.Check(context.Background())
	if st := fx.Status(); st.State != "error" || st.Monitors != 2 || fx.view("blog").Name != before.Name {
		t.Errorf("without the file: %+v", st)
	}
	// Back to the very same content: valid again, and it says so.
	fx.sent = nil
	fx.change(two)
	fx.ok()
	if len(fx.sent) != 1 || fx.sent[0].Severity != notify.SeverityInfo {
		t.Errorf("%+v", fx.sent)
	}
}

func TestRestartWithABrokenFile(t *testing.T) {
	dir, path := t.TempDir(), fileWith(t, two+"notifications:\n  quietHours: {from: \"22:00\", to: \"07:00\"}\n")
	fx := start(t, dir, path)
	fx.ok()
	id := fx.view("blog").ID
	write(t, path, "nonsense")
	again := start(t, dir, path)
	if again.view("blog").ID != id || !again.Settings.Managed().QuietHours || again.Status().State != "error" || len(again.sent) != 1 {
		t.Errorf("%+v, %d notices", again.Status(), len(again.sent))
	}
	if third := start(t, dir, path); len(third.sent) != 0 {
		t.Error("the same error is told after each restart")
	}
}

func TestRemovedEntryIsArchivedAndComesBack(t *testing.T) {
	ctx := context.Background()
	fx := start(t, t.TempDir(), fileWith(t, two))
	id := fx.view("router").ID
	one := "version: 1\nmonitors:\n  blog: {name: Blog, type: http, target: https://blog.example.com}\n"
	fx.change(one)
	fx.ok()
	v, ok := fx.Engine.View(id)
	if !ok || v.ArchivedAt == nil || v.ConfigKey != "" {
		t.Fatalf("%v %+v", ok, v)
	}
	fx.change(two)
	if v := fx.view("router"); v.ID != id || v.ArchivedAt != nil {
		t.Errorf("came back as %+v", v)
	}
	// Also when a person deleted it in the meantime.
	fx.change(one)
	if err := fx.Engine.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	fx.change(two)
	if v := fx.view("router"); v.ID != id {
		t.Errorf("came back as %d, was %d", v.ID, id)
	}
}

func TestManagedMonitorIsReadOnly(t *testing.T) {
	ctx := context.Background()
	fx := start(t, t.TempDir(), fileWith(t, two))
	web, err := fx.Engine.Create(ctx, uptime.Config{Name: "Web", Type: "tcp", Target: "192.0.2.9:22"})
	if err != nil {
		t.Fatal(err)
	}
	v := fx.view("blog")
	cfg, tok, _ := fx.Engine.Snapshot(v.ID)
	_, upd := fx.Engine.Update(ctx, cfg)
	_, pause := fx.Engine.SetPaused(ctx, v.ID, true)
	_, arch := fx.Engine.SetArchived(ctx, v.ID, true)
	_, _, rest := fx.Engine.Restore(ctx, cfg, tok, 0)
	for i, err := range []error{upd, pause, arch, rest, fx.Engine.Delete(ctx, v.ID)} {
		if err != uptime.ErrManaged {
			t.Errorf("%d: %v", i, err)
		}
	}
	// What the web created is not touched.
	fx.change("version: 1\nmonitors: {}\n")
	if w, ok := fx.Engine.View(web.ID); !ok || w.ArchivedAt != nil || w.Name != "Web" {
		t.Errorf("%+v", w)
	}
}

func TestAdopt(t *testing.T) {
	ctx := context.Background()
	fx := start(t, t.TempDir(), fileWith(t, "version: 1\nmonitors: {}\n"))
	web, _ := fx.Engine.Create(ctx, uptime.Config{Name: "Nas", Type: "tcp", Target: "192.0.2.9:22", Notify: true})
	entry := "version: 1\nmonitors:\n  nas: {name: Storage, type: tcp, target: \"192.0.2.9:22\", adopt: 1}\n"
	fx.change(entry)
	fx.ok()
	if v := fx.view("nas"); v.ID != web.ID || v.Name != "Storage" {
		t.Errorf("%+v", v)
	}
	// A new key with the same number takes the monitor over: a rename.
	fx.change(strings.ReplaceAll(entry, "nas:", "storage:"))
	fx.ok()
	if v := fx.view("storage"); v.ID != web.ID {
		t.Errorf("%+v", v)
	}
	other, _ := fx.Engine.Create(ctx, uptime.Config{Name: "Mail", Type: "tcp", Target: "192.0.2.10:25"})
	fx.change(entry + "  mail: {name: X, type: http, target: https://x.example.com, adopt: 2}\n")
	st := fx.Status()
	if other.ID != 2 || st.State != "error" || st.Problems[0].Line != 4 || st.Problems[0].Entry != "monitors.mail" {
		t.Errorf("%d %+v", other.ID, st)
	}
	if v := fx.view("storage"); v.ID != web.ID {
		t.Error("a refused file was applied in part")
	}
}

// A key that already has a monitor takes over the one "adopt" names.
func TestAdoptOnAKnownKey(t *testing.T) {
	ctx := context.Background()
	fx := start(t, t.TempDir(), fileWith(t, two))
	old := fx.view("router").ID
	web, _ := fx.Engine.Create(ctx, uptime.Config{Name: "Router", Type: "ping", Target: "192.0.2.7", Notify: true})
	adopt := func(id int64) string {
		return strings.ReplaceAll(two, "target: 192.0.2.1}", fmt.Sprintf("target: 192.0.2.1, adopt: %d}", id))
	}
	fx.change(adopt(web.ID))
	fx.ok()
	if v := fx.view("router"); v.ID != web.ID {
		t.Errorf("the entry kept %d", v.ID)
	}
	if v, ok := fx.Engine.View(old); !ok || v.ArchivedAt == nil || v.ConfigKey != "" {
		t.Errorf("the former monitor: %+v", v)
	}
	if v := fx.view("blog"); !slices.Equal(v.ParentIDs, []int64{web.ID}) {
		t.Errorf("blog depends on %v", v.ParentIDs)
	}
	// Deleting the line afterwards changes nothing.
	fx.change(two)
	fx.ok()
	if v := fx.view("router"); v.ID != web.ID {
		t.Errorf("without the line: %d", v.ID)
	}
	// The same safeguard as for a new key.
	fx.change(adopt(fx.view("blog").ID))
	if st := fx.Status(); st.State != "error" || st.Problems[0].Entry != "monitors.router" {
		t.Errorf("%+v", st)
	}
	// A key that comes back, naming another monitor than the one it had.
	const one = "version: 1\nmonitors:\n  blog: {name: Blog, type: http, target: https://blog.example.com}\n"
	fx.change(one)
	fx.ok()
	fx.change(adopt(old))
	fx.ok()
	if v := fx.view("router"); v.ID != old || v.ArchivedAt != nil {
		t.Errorf("came back as %+v", v)
	}
}

// The number of a monitor of another Farranest is ignored for good, also when
// a monitor of this one gets it later.
func TestAdoptIgnoredStaysIgnored(t *testing.T) {
	file := strings.ReplaceAll(two, "target: 192.0.2.1}", "target: 192.0.2.1, adopt: 3}")
	fx := start(t, t.TempDir(), fileWith(t, file))
	fx.ok()
	id := fx.view("router").ID
	web, _ := fx.Engine.Create(context.Background(), uptime.Config{Name: "Mail", Type: "tcp", Target: "192.0.2.10:25"})
	if web.ID != 3 {
		t.Fatalf("the test needs monitor 3, got %d", web.ID)
	}
	fx.change(strings.ReplaceAll(file, "name: Router", "name: Gateway"))
	fx.ok()
	if v := fx.view("router"); v.ID != id || v.Name != "Gateway" {
		t.Errorf("%+v", v)
	}
}

// Undoing a change the engine refused leaves no error behind.
func TestBackToTheAppliedFileAfterARefusal(t *testing.T) {
	fx := start(t, t.TempDir(), fileWith(t, two))
	fx.Engine.Create(context.Background(), uptime.Config{Name: "Mail", Type: "tcp", Target: "192.0.2.10:25"})
	fx.change(two + "  mail: {name: X, type: http, target: https://x.example.com, adopt: 3}\n")
	if st := fx.Status(); st.State != "error" {
		t.Fatalf("%+v", st)
	}
	fx.sent = nil
	fx.change(two)
	fx.ok()
	if len(fx.sent) != 1 || fx.sent[0].Severity != notify.SeverityInfo {
		t.Errorf("%+v", fx.sent)
	}
}

func TestStartDoesNotTrustOneReading(t *testing.T) {
	dir, path := t.TempDir(), fileWith(t, two)
	id := start(t, dir, path).view("router").ID
	write(t, path, "version: 1\nmonitors:\n  blog: {name: Blog, type: http, target: https://blog.example.com}\n")
	fx := open(t, dir, path)
	if v := fx.view("router"); v.ID != id || v.ArchivedAt != nil {
		t.Errorf("%+v", v)
	}
	fx.change(two)
	fx.ok()
	if v := fx.view("router"); v.ID != id || v.ArchivedAt != nil {
		t.Errorf("%+v", v)
	}
}

// The web saves a monitor while the file takes it over: whoever is first, the
// monitor ends up as the file says, in memory and in the database.
func TestWebChangesDuringAnAdoption(t *testing.T) {
	ctx := context.Background()
	fx := start(t, t.TempDir(), fileWith(t, "version: 1\nmonitors: {}\n"))
	file := "version: 1\nmonitors:\n"
	for i := range 25 {
		web, err := fx.Engine.Create(ctx, uptime.Config{Name: "Web", Type: "tcp", Target: "192.0.2.9:22", Notify: true})
		if err != nil {
			t.Fatal(err)
		}
		file += fmt.Sprintf("  k%d: {name: From file, type: tcp, target: \"192.0.2.9:22\", adopt: %d}\n", i, web.ID)
		stop, wg := make(chan struct{}), sync.WaitGroup{}
		for _, change := range []func() error{
			func() error { _, err := fx.Engine.Update(ctx, web.Config); return err },
			func() error { _, err := fx.Engine.SetPaused(ctx, web.ID, true); return err },
			func() error { _, err := fx.Engine.SetArchived(ctx, web.ID, true); return err },
		} {
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					if err := change(); err == uptime.ErrManaged {
						return
					} else if err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
		fx.change(file)
		close(stop)
		wg.Wait()
		fx.ok()
		v := fx.view(fmt.Sprintf("k%d", i))
		var stored string
		fx.Store.DB.QueryRow(`SELECT config FROM monitors WHERE id=?`, web.ID).Scan(&stored)
		var c uptime.Config
		json.Unmarshal([]byte(stored), &c)
		for where, c := range map[string]uptime.Config{"memory": v.Config, "database": c} {
			if c.Name != "From file" || c.Paused || c.ArchivedAt != nil {
				t.Fatalf("round %d, %s: %+v", i, where, c)
			}
		}
	}
}

func TestCycleThroughAWebMonitor(t *testing.T) {
	ctx := context.Background()
	fx := start(t, t.TempDir(), fileWith(t, two))
	web, _ := fx.Engine.Create(ctx, uptime.Config{Name: "Web", Type: "tcp", Target: "192.0.2.9:22", ParentIDs: []int64{fx.view("blog").ID}})
	fx.Machines = func() []Machine { return []Machine{{ID: 7, MonitorID: web.ID, Name: "atlas"}} }
	fx.change(strings.ReplaceAll(two, "target: 192.0.2.1}", "target: 192.0.2.1, dependsOn: \"machine:atlas\"}"))
	if st := fx.Status(); st.State != "error" || !strings.Contains(st.Problems[0].Message, "loop") {
		t.Errorf("%+v", st)
	}
}

const secretFile = `version: 1
monitors:
  api:
    name: API
    type: http
    target: https://api.example.com
    auth: {type: bearer, token: {env: TEST_API_TOKEN}}
notifications:
  ntfy: {topic: homelab, token: {env: TEST_NTFY_TOKEN}, minSeverity: warning}
  channels:
    family: {name: Family, url: {env: TEST_CHANNEL_URL}}
`

func TestSecrets(t *testing.T) {
	t.Setenv("TEST_API_TOKEN", "hunter2-api")
	t.Setenv("TEST_NTFY_TOKEN", "hunter2-ntfy")
	t.Setenv("TEST_CHANNEL_URL", "generic://hooks.example.com/hunter2-channel")
	dir := t.TempDir()
	fx := start(t, dir, fileWith(t, secretFile))
	fx.ok()
	cfg, _, _ := fx.Engine.Snapshot(fx.view("api").ID)
	if fx.Settings.Reveal(uptime.FieldAuthSecret, cfg.AuthSecret) != "hunter2-api" {
		t.Error("the token is not the variable's")
	}
	var kept int
	fx.Store.DB.QueryRow(`SELECT (SELECT count(*) FROM monitors WHERE config LIKE '%hunter2%') + (SELECT count(*) FROM kv WHERE value LIKE '%hunter2%') + (SELECT count(*) FROM audit WHERE summary LIKE '%hunter2%')`).Scan(&kept)
	if kept != 0 || strings.Contains(fx.log.String(), "hunter2") {
		t.Error("a secret is stored or logged in plain")
	}
	// Nothing changed: nothing is sealed again or applied again.
	again := start(t, dir, fx.Path)
	var applied int
	again.Store.DB.QueryRow(`SELECT count(*) FROM audit WHERE action='config.apply'`).Scan(&applied)
	if applied != 1 {
		t.Errorf("applied %d times", applied)
	}
	// A new value of the variable is a change even if the file is the same.
	t.Setenv("TEST_API_TOKEN", "hunter3")
	again.change(secretFile)
	cfg, _, _ = again.Engine.Snapshot(again.view("api").ID)
	if again.Settings.Reveal(uptime.FieldAuthSecret, cfg.AuthSecret) != "hunter3" {
		t.Error("the new token is not in use")
	}
	t.Setenv("TEST_API_TOKEN", "")
	again.change(secretFile)
	if st := again.Status(); st.State != "error" || st.Problems[0].Line != 7 {
		t.Errorf("%+v", st)
	}
}

func TestManagedSettings(t *testing.T) {
	ctx := context.Background()
	t.Setenv("TEST_CHANNEL_URL", "generic://hooks.example.com/x")
	const file = `version: 1
notifications:
  quietHours: {from: "22:00", to: "07:00"}
  channels:
    family: {name: Family, url: {env: TEST_CHANNEL_URL}}
`
	fx := start(t, t.TempDir(), fileWith(t, "version: 1\nmonitors: {}\n"))
	before := fx.Settings.Get()
	fx.change(file)
	fx.ok()
	n := fx.Settings.Get().Notifications
	if !n.Quiet.Enabled || len(n.Shoutrrr) != 1 || n.Shoutrrr[0].ID != "file-family" {
		t.Fatalf("%+v", n)
	}
	set := func(fn func(*settings.Notifications)) error {
		_, err := fx.Settings.Update(ctx, func(a *settings.All) error {
			a.Notifications.Shoutrrr = slices.Clone(a.Notifications.Shoutrrr)
			fn(&a.Notifications)
			return nil
		})
		return err
	}
	if err := set(func(n *settings.Notifications) { n.Quiet.From = "23:00" }); err != settings.ErrManaged {
		t.Errorf("quiet hours: %v", err)
	}
	if err := set(func(n *settings.Notifications) { n.Shoutrrr = nil }); err != settings.ErrManaged {
		t.Errorf("channel: %v", err)
	}
	if err := set(func(n *settings.Notifications) { n.Ntfy.Topic = "mine" }); err != nil {
		t.Errorf("ntfy is not in the file: %v", err)
	}
	// Undoing an older change of the web leaves the file's part alone.
	if err := fx.Settings.Replace(ctx, before); err != nil {
		t.Fatal(err)
	}
	if n := fx.Settings.Get().Notifications; !n.Quiet.Enabled || len(n.Shoutrrr) != 1 || n.Ntfy.Topic != "" {
		t.Errorf("%+v", n)
	}
	// Without the section nothing changes: losing it is an error.
	fx.change("version: 1\nmonitors: {}\n")
	if st := fx.Status(); st.State != "error" || !strings.Contains(st.Problems[0].Message, "channels: {}") || !fx.Settings.Get().Notifications.Shoutrrr[0].Enabled {
		t.Errorf("%+v", st)
	}
	if m := fx.Status().Problems[0].Message; l10n.Translate("es", m) == m {
		t.Errorf("not in Spanish: %s", m)
	}
	// Out of the file: the channel is off and both can be changed again.
	fx.change("version: 1\nmonitors: {}\nnotifications: {channels: {}}\n")
	fx.ok()
	if n := fx.Settings.Get().Notifications; !n.Quiet.Enabled || n.Shoutrrr[0].Enabled {
		t.Errorf("%+v", n)
	}
	if err := set(func(n *settings.Notifications) { n.Shoutrrr, n.Quiet.Enabled = nil, false }); err != nil {
		t.Error(err)
	}
}

func TestWithoutAPathTheWebTakesOver(t *testing.T) {
	dir := t.TempDir()
	fx := start(t, dir, fileWith(t, two+"notifications:\n  quietHours: {from: \"22:00\", to: \"07:00\"}\n"))
	id := fx.view("blog").ID
	off := start(t, dir, "")
	v, _ := off.Engine.View(id)
	if v.ConfigKey != "" || v.ArchivedAt != nil || off.Settings.Managed().QuietHours || off.Status().State != "off" {
		t.Errorf("%+v %+v", v, off.Status())
	}
	if _, err := off.Engine.SetPaused(context.Background(), id, true); err != nil {
		t.Error(err)
	}
}

func TestContainerMachine(t *testing.T) {
	fx := start(t, t.TempDir(), fileWith(t, `version: 1
monitors:
  far: {name: Far, type: docker, target: app, machine: atlas}
  near: {name: Near, type: docker, target: app, machine: hub}
`))
	fx.ok()
	if far, near := fx.view("far"), fx.view("near"); far.MachineID != 7 || near.MachineID != 0 {
		t.Errorf("%d %d", far.MachineID, near.MachineID)
	}
}

func TestCheckFrom(t *testing.T) {
	fx := start(t, t.TempDir(), fileWith(t, `version: 1
monitors:
  far: {name: Far, type: http, target: "http://127.0.0.1:8080", checkFrom: atlas}
  near: {name: Near, type: tcp, target: "127.0.0.1:22", checkFrom: hub}
`))
	fx.ok()
	hub := int64(0)
	for _, m := range fx.Machines() {
		if m.Local {
			hub = m.ID
		}
	}
	if far, near := fx.view("far"), fx.view("near"); far.CheckFrom != 7 || near.CheckFrom != hub || hub == 0 {
		t.Errorf("%d %d (hub %d)", far.CheckFrom, near.CheckFrom, hub)
	}

	bad := start(t, t.TempDir(), fileWith(t, `version: 1
monitors:
  far:
    type: http
    target: "http://127.0.0.1:8080"
    name: Far
    checkFrom: nowhere
`))
	ps := bad.Status().Problems
	if len(ps) != 1 || ps[0].Line != 7 || !strings.Contains(ps[0].Message, "nowhere") {
		t.Errorf("%+v", ps)
	}
	if _, ps := Parse([]byte("version: 1\nmonitors:\n  a: {name: A, type: tls, target: x, checkFrom: atlas}\n"), lookupIn(nil)); len(ps) != 1 {
		t.Errorf("a certificate can't be checked from a machine: %+v", ps)
	}
}

// Exported without its machine, a monitor must not come back checked from the hub.
func TestExportCheckFromLostMachine(t *testing.T) {
	fx := start(t, t.TempDir(), "")
	fx.Engine.Create(context.Background(), uptime.Config{Name: "Far", Type: "tcp", Target: "127.0.0.1:22", CheckFrom: 99, Paused: true})
	out, err := Export(fx.Engine.Views(), fx.Machines())
	if err != nil {
		t.Fatal(err)
	}
	f, ps := Parse(out, lookupIn(nil))
	if len(ps) > 0 {
		t.Fatalf("%v\n%s", ps, out)
	}
	if _, ps := fx.resolve(f); len(ps) != 1 {
		t.Errorf("%v\n%s", ps, out)
	}
}

// The exported file adopts what it was exported from and changes nothing.
func TestExportRoundTrip(t *testing.T) {
	ctx := context.Background()
	fx := start(t, t.TempDir(), "")
	router, _ := fx.Engine.Create(ctx, uptime.Config{Name: "Router", Type: "ping", Target: "192.0.2.1", Notify: true, ParentIDs: []int64{70}})
	fx.Engine.Create(ctx, uptime.Config{Name: "Büro: true", Type: "http", Target: "https://m.example.com", Notify: false, Group: "Media", Tags: []string{"no", "tv"},
		Method: "POST", Body: "{\"a\": 1}\n", Headers: []uptime.HTTPHeader{{Name: "X-Api-Key", Value: "hunter2-a", Secret: true}, {Name: "Accept", Value: "text/html"}, {Name: "Cookie", Value: "hunter2-b"}},
		Auth: "basic", AuthUser: "u", AuthSecret: "hunter2-c", ParentIDs: []int64{router.ID}, DegradedCodes: []int{}, Interval: 300, Keyword: "123"})
	fx.Engine.Create(ctx, uptime.Config{Name: "Router", Type: "push", Grace: 60, Notify: true})
	fx.Engine.Create(ctx, uptime.Config{Name: "App", Type: "docker", Target: "app", MachineID: 7, Paused: true, Notify: true})
	fx.Engine.Create(ctx, uptime.Config{Name: "Loopback", Type: "tcp", Target: "127.0.0.1:22", CheckFrom: 7, Notify: true})
	fx.Engine.Create(ctx, uptime.Config{Name: "example.org", Type: "domain", Target: "example.org", Notify: true})
	fx.Engine.Create(ctx, uptime.Config{Name: "mx", Type: "dns", Target: "example.org", DNSRecordType: "MX", Notify: true})
	fx.Engine.Create(ctx, uptime.Config{Name: "Disk", Type: "machine", Target: "x", MachineID: 7, Notify: true})
	before := fx.Engine.Views()
	out, err := Export(before, fx.Machines())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "hunter2") || strings.Contains(string(out), "Disk") {
		t.Fatalf("\n%s", out)
	}
	f, ps := Parse(out, lookupIn(map[string]string{
		"env:B_RO_TRUE_X_API_KEY": "hunter2-a", "env:B_RO_TRUE_COOKIE": "hunter2-b", "env:B_RO_TRUE_PASSWORD": "hunter2-c"}))
	if len(ps) > 0 {
		t.Fatalf("%v\n%s", ps, out)
	}
	items, ps := fx.resolve(f)
	if len(ps) > 0 {
		t.Fatal(ps)
	}
	res, err := fx.Engine.ApplyManaged(ctx, items, change{&settings.ManagedUpdate{S: fx.Settings, Change: func(*settings.All) error { return nil }}, state{}})
	if err != nil {
		t.Fatal(err)
	}
	// Only the cookie changes: from now on it is stored as a secret.
	if len(res.Created)+len(res.Retired) != 0 || !slices.Equal(res.Updated, []string{"Büro: true"}) {
		t.Errorf("%+v\n%s", res, out)
	}
}

// Two monitors must not ask for the same variable: one value would be sent to
// both servers.
func TestExportSecretVariablesAreDistinct(t *testing.T) {
	fx := start(t, t.TempDir(), "")
	ctx := context.Background()
	for _, c := range []uptime.Config{
		{Name: "jellyfin", Headers: []uptime.HTTPHeader{{Name: "Api-Token", Value: "a", Secret: true}}},
		{Name: "jellyfin api", Auth: "bearer", AuthSecret: "b"},
		{Name: "jellyfin api 2", Auth: "bearer", AuthSecret: "c"},
	} {
		c.Type, c.Target, c.Paused = "http", "https://m.example.com", true
		if _, err := fx.Engine.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	out, err := Export(fx.Engine.Views(), fx.Machines())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`\{env: (\w+)\}`).FindAllStringSubmatch(string(out), -1) {
		if seen[m[1]] {
			t.Errorf("%s is asked twice:\n%s", m[1], out)
		}
		seen[m[1]] = true
	}
	if len(seen) != 3 {
		t.Errorf("%d variables\n%s", len(seen), out)
	}
}

// A file exported before, with a variable two monitors share, still loads.
func TestExportWithSharedVariableStillLoads(t *testing.T) {
	src := `version: 1
monitors:
  jellyfin:
    name: jellyfin
    type: http
    target: https://m.example.com
    headers:
      Api-Token: {env: JELLYFIN_API_TOKEN}
  jellyfin-api:
    name: jellyfin api
    type: http
    target: https://m.example.com
    auth:
      type: bearer
      token: {env: JELLYFIN_API_TOKEN}
`
	if _, ps := Parse([]byte(src), lookupIn(map[string]string{"env:JELLYFIN_API_TOKEN": "hunter2"})); len(ps) > 0 {
		t.Fatal(ps)
	}
}

// A push monitor from when three failures were the default keeps them, though
// its entry does not say so; a new one alerts at the first.
func TestPushRetries(t *testing.T) {
	const push = "version: 1\nmonitors:\n  copy: {name: %s, type: push, interval: 86400%s}\n"
	fx := start(t, t.TempDir(), fileWith(t, fmt.Sprintf(push, "Copy", "")))
	fx.ok()
	if n := fx.view("copy").Retries; n != 1 {
		t.Errorf("new: %d retries", n)
	}
	fx.change(fmt.Sprintf(push, "Copy", ", retries: 3"))
	fx.change(fmt.Sprintf(push, "Nightly copy", ""))
	if v := fx.view("copy"); v.Retries != 3 || v.Name != "Nightly copy" {
		t.Errorf("from before: %q, %d retries", v.Name, v.Retries)
	}
	fx.change(fmt.Sprintf(push, "Copy", ", retries: 1"))
	if n := fx.view("copy").Retries; n != 1 {
		t.Errorf("changed in the file: %d retries", n)
	}
}
