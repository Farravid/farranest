package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/dockerapi"
)

func lookAgent() *Agent {
	return &Agent{Cfg: &Config{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// ask sends a command the way the hub does.
func ask(t *testing.T, a *Agent, name string, args, out any) error {
	t.Helper()
	m := agentproto.Msg("cmd", args)
	m.Name = name
	var r agentproto.Message
	a.Handle(context.Background(), m, func(x agentproto.Message) { r = x })
	if r.Error != "" {
		return errors.New(r.Error)
	}
	if out != nil {
		if err := json.Unmarshal(r.Data, out); err != nil {
			t.Fatal(err)
		}
	}
	return nil
}

func lookCommands() (out []string) {
	for c := range agentproto.Commands {
		if strings.HasPrefix(c, "look.") {
			out = append(out, c)
		}
	}
	return
}

func TestLookIsOnUnlessTheOwnerTurnsItOff(t *testing.T) {
	for yml, want := range map[string]bool{"": true, "allow: {}": true, "allow: {look: true}": true, "allow: {look: false}": false} {
		p := filepath.Join(t.TempDir(), "agent.yml")
		os.WriteFile(p, []byte(yml), 0o600)
		c, err := LoadConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		if c.CanLook() != want {
			t.Errorf("%q: %v", yml, c.CanLook())
		}
	}
	a := lookAgent()
	off := false
	a.Cfg.Allow.Look = &off
	for _, c := range lookCommands() {
		if err := ask(t, a, c, map[string]string{}, nil); err == nil || !strings.Contains(err.Error(), "allow.look") {
			t.Errorf("%s with allow.look false: %v", c, err)
		}
	}
}

func TestLookRefusesHostileArguments(t *testing.T) {
	a := lookAgent()
	a.Docker = &containers.Collector{Client: dockerapi.New("tcp://127.0.0.1:1")}
	a.look.Journal = func(context.Context, []string) (io.ReadCloser, error) {
		t.Error("journalctl was started")
		return nil, io.EOF
	}
	logs := func(q agentproto.LookLogsArgs) any { return q }
	for i, c := range []struct {
		name string
		args any
	}{
		{"look.logs", nil},
		{"look.logs", "not an object"},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "file"})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "unit", Unit: "--file=/etc/shadow"})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "unit", Unit: "*.service"})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "unit", Unit: "a.service\n--root=/"})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "unit", Unit: "../a.service"})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "container", Container: "../images/json?x="})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "system", Boot: "-1 --file=x"})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "system", Priority: "9"})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "system", Lines: 1 << 30})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "system", Lines: -1})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "system", Since: -5})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "system", Since: 2000, Until: 1000})},
		{"look.logs", logs(agentproto.LookLogsArgs{Source: "system", Text: strings.Repeat("x", 1000)})},
		{"look.usage", agentproto.LookUsageArgs{Path: "relative"}},
		{"look.usage", agentproto.LookUsageArgs{Path: "/srv/../etc"}},
		{"look.usage", agentproto.LookUsageArgs{Path: "/tmp\x00/x"}},
		{"look.units", agentproto.LookUnitsArgs{State: "broken"}},
		{"look.units", agentproto.LookUnitsArgs{Type: "exe"}},
		{"look.unit", agentproto.LookUnitArgs{Unit: "/etc/shadow"}},
		{"look.container", agentproto.LookContainerArgs{Container: "a/../../secrets"}},
		{"look.files", agentproto.LookFilesArgs{Container: "a?x=1"}},
		{"look.file", agentproto.LookFilesArgs{Container: "", Path: "/etc/shadow"}},
		{"look.disk\n", nil},
		{"look.shell", map[string]string{"cmd": "id"}},
		{"look.usage", agentproto.LookUsageArgs{Path: "/" + strings.Repeat("x", 100<<10)}},
	} {
		if err := ask(t, a, c.name, c.args, nil); err == nil {
			t.Errorf("%d %s accepted %v", i, c.name, c.args)
		}
	}
}

// The journal here is newest first, as journalctl --reverse gives it.
func fakeJournal(lines ...string) (func(context.Context, []string) (io.ReadCloser, error), *[]string) {
	var got []string
	return func(_ context.Context, args []string) (io.ReadCloser, error) {
		got = args
		return io.NopCloser(strings.NewReader(strings.Join(lines, "\n") + "\n")), nil
	}, &got
}

func TestLookJournal(t *testing.T) {
	a := lookAgent()
	var args *[]string
	a.look.Journal, args = fakeJournal(
		`{"__REALTIME_TIMESTAMP":"5000000","MESSAGE":"disk full","PRIORITY":"3","_SYSTEMD_UNIT":"app.service","SYSLOG_IDENTIFIER":"app"}`,
		`{"__REALTIME_TIMESTAMP":"4000000","MESSAGE":"login password=hunter22 Disk","PRIORITY":"6"}`,
		`not json`,
		`{"__REALTIME_TIMESTAMP":"3000000","MESSAGE":null}`,
		`{"__REALTIME_TIMESTAMP":"2000000","MESSAGE":[100,105,115,107]}`,
		`{"__REALTIME_TIMESTAMP":"1000000","MESSAGE":"disk too old"}`,
	)
	var out agentproto.LookLogs
	q := agentproto.LookLogsArgs{Source: "unit", Unit: "app.service", Since: 1500, Until: 6000, Priority: "warning", Boot: "previous", Text: "DISK"}
	if err := ask(t, a, "look.logs", q, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Lines) != 3 || out.Lines[0].Line != "disk" || out.Lines[2].Priority != "err" || out.Lines[2].Unit != "app.service" || out.Truncated {
		t.Fatalf("%+v", out)
	}
	if strings.Contains(out.Lines[1].Line, "hunter") {
		t.Error("a password left the machine")
	}
	for _, want := range []string{"--reverse", "--since=@1", "--until=@7", "--priority=warning", "--boot=-1", "--unit=app.service"} {
		if !slices.Contains(*args, want) {
			t.Errorf("journalctl without %s: %v", want, *args)
		}
	}
	// Asking for the secret itself must not confirm it.
	q.Text = "hunter22"
	if err := ask(t, a, "look.logs", q, &out); err != nil || len(out.Lines) != 0 {
		t.Errorf("searching for a hidden value: %+v %v", out, err)
	}
	q = agentproto.LookLogsArgs{Source: "kernel", Lines: 1}
	if err := ask(t, a, "look.logs", q, &out); err != nil || len(out.Lines) != 1 || out.Lines[0].Line != "disk full" || !out.Truncated {
		t.Errorf("the newest one: %+v %v", out, err)
	}
	if !slices.Contains(*args, "_TRANSPORT=kernel") {
		t.Error(*args)
	}
}

func TestLookJournalHugeOutput(t *testing.T) {
	a := lookAgent()
	long := `{"__REALTIME_TIMESTAMP":"1000000","MESSAGE":"` + strings.Repeat("a", 900<<10) + `"}`
	endless := `{"__REALTIME_TIMESTAMP":"1000000","MESSAGE":"` + strings.Repeat("b", 3<<20) + `"}`
	lines := []string{endless}
	for range 40 {
		lines = append(lines, long)
	}
	for i := range 3000 {
		lines = append(lines, fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"1000000","MESSAGE":"%d %s"}`, i, strings.Repeat("c", 2000)))
	}
	a.look.Journal, _ = fakeJournal(lines...)
	var out agentproto.LookLogs
	if err := ask(t, a, "look.logs", agentproto.LookLogsArgs{Source: "system", Lines: 2000}, &out); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range out.Lines {
		if len(l.Line) > agentproto.MaxLookMessage+3 || strings.HasPrefix(l.Line, "b") {
			t.Fatalf("a line of %d bytes", len(l.Line))
		}
		n += len(l.Line)
	}
	if !out.Truncated || n > maxJournal || len(out.Lines) < 100 {
		t.Errorf("%d lines, %d bytes, truncated %v", len(out.Lines), n, out.Truncated)
	}
}

// What never returns costs one goroutine per place, not one per request.
func TestBoundedDoesNotPileUp(t *testing.T) {
	var g gate
	stuck, started := make(chan struct{}), make(chan struct{}, 10)
	hang := func() error {
		_, err := bounded(context.Background(), &g, "x", 1, 10*time.Millisecond, func(context.Context) (int, error) {
			started <- struct{}{}
			<-stuck
			return 1, nil
		})
		return err
	}
	if err := hang(); err != errLookSlow {
		t.Fatal(err)
	}
	for range 5 {
		if err := hang(); err != errLookBusy {
			t.Fatal(err)
		}
	}
	if len(started) != 1 {
		t.Errorf("%d reads started", len(started))
	}
	close(stuck)
	for i := 0; ; i++ {
		if v, err := bounded(context.Background(), &g, "x", 1, time.Second, func(context.Context) (int, error) { return 2, nil }); err == nil && v == 2 {
			return
		}
		if i > 500 {
			t.Fatal("the place was never given back")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// dockerStub answers like the socket proxy.
func dockerStub(t *testing.T, inspect map[string]any, logs func(w http.ResponseWriter, r *http.Request)) *containers.Collector {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/containers/app/json":
			json.NewEncoder(w).Encode(inspect)
		case r.URL.Path == "/containers/app/logs" && logs != nil:
			logs(w, r)
		case r.URL.Path == "/events" && inspect["others"] != nil && r.URL.Query().Get("filters") == "{}" && r.URL.Query().Get("since") == "1":
			io.WriteString(w, inspect["others"].(string))
		case r.URL.Path == "/events" && inspect["events"] != nil:
			io.WriteString(w, inspect["events"].(string))
		default:
			w.WriteHeader(403)
		}
	}))
	t.Cleanup(srv.Close)
	return &containers.Collector{Client: dockerapi.New(srv.URL)}
}

func TestLookContainerLogs(t *testing.T) {
	a := lookAgent()
	var query string
	a.Docker = dockerStub(t, nil, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		for i := range 500 {
			fmt.Fprintf(w, "2026-01-02T03:04:05.%03dZ line %d token=hunter22\n", i, i)
		}
	})
	var out agentproto.LookLogs
	if err := ask(t, a, "look.logs", agentproto.LookLogsArgs{Source: "container", Container: "app", Text: "LINE 4", Lines: 3}, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Lines) != 3 || !strings.HasPrefix(out.Lines[2].Line, "line 499") || !strings.HasPrefix(out.Lines[0].Line, "line 497") || !out.Truncated || strings.Contains(fmt.Sprint(out), "hunter") {
		t.Errorf("%+v", out)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 100e6, time.UTC).UnixMilli()
	if err := ask(t, a, "look.logs", agentproto.LookLogsArgs{Source: "container", Container: "app", Since: at, Until: at + 9}, &out); err != nil || len(out.Lines) != 10 || out.Truncated {
		t.Errorf("%d lines %v %v", len(out.Lines), out.Truncated, err)
	}
	if !strings.Contains(query, "since=1767323045") || !strings.Contains(query, "until=1767323046") {
		t.Error(query)
	}
	if err := ask(t, a, "look.logs", agentproto.LookLogsArgs{Source: "container", Container: "app", Priority: "err"}, &out); err == nil {
		t.Error("a priority was accepted for a container")
	}
}

func TestLookContainer(t *testing.T) {
	a := lookAgent()
	in := map[string]any{
		"Id": strings.Repeat("ab", 32), "Name": "/app", "RestartCount": 4,
		"State":      map[string]any{"Status": "running", "FinishedAt": "0001-01-01T00:00:00Z", "Health": map[string]any{"Status": "unhealthy", "FailingStreak": 3, "Log": []any{map[string]any{"ExitCode": 1, "Output": "curl: (7) password=hunter22 " + strings.Repeat("x", 9000)}}}},
		"HostConfig": map[string]any{"RestartPolicy": map[string]any{"Name": "on-failure", "MaximumRetryCount": 5}},
		"Config": map[string]any{"Image": "app:1", "User": "1000", "Entrypoint": []string{"mysqld"}, "Cmd": []string{"--password", "hunter22", "-phunter22"},
			"Env": []string{"DB_PASSWORD=hunter22", "DB_HOST=db:5432"}, "Healthcheck": map[string]any{"Test": []string{"CMD", "curl", "-u", "a:hunter22", "localhost"}}},
		"Mounts": []any{map[string]any{"Type": "bind", "Source": "/srv/app", "Destination": "/data", "RW": true}},
		"events": `{"Action":"die","time":1767323045,"Actor":{"Attributes":{"exitCode":"137"}}}` + "\n",
	}
	a.Docker = dockerStub(t, in, nil)
	var out agentproto.LookContainer
	if err := ask(t, a, "look.container", agentproto.LookContainerArgs{Container: "app"}, &out); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "hunter") {
		t.Errorf("a secret left the machine: %s", b)
	}
	if out.Restart != "on-failure:5" || out.User != "1000" || out.FinishedAt != "" || len(out.Mounts) != 1 || out.Health == nil || len(out.Health.Checks[0].Output) > 5000 ||
		len(out.Events) != 1 || out.Events[0].ExitCode != "137" || !slices.Equal(out.EnvNames, []string{"DB_HOST", "DB_PASSWORD"}) || len(out.EnvHints) != 1 || out.Note != "" || out.EventsSince != 1767323045000 {
		t.Errorf("%s", b)
	}
	// Docker has events of others, and none of this one.
	in["others"] = `{"Action":"exec_start","time":1767320000}` + "\n" + `{"Action":"exec_die","time":1767320009}` + "\n"
	if err := ask(t, a, "look.container", agentproto.LookContainerArgs{Container: "app"}, &out); err != nil || out.EventsSince != 1767320000000 {
		t.Errorf("the oldest event of the machine: %d %v", out.EventsSince, err)
	}
	delete(in, "events")
	if err := ask(t, a, "look.container", agentproto.LookContainerArgs{Container: "app"}, &out); err != nil || !strings.Contains(out.Note, "EVENTS=1") {
		t.Errorf("without events: %q %v", out.Note, err)
	}
}

// appDir writes an app with a compose file and a data folder.
func appDir(t *testing.T) (dir string, inspect map[string]any) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for p, s := range map[string]string{
		"app/compose.yml":           "services:\n  app:\n    image: app:1\n    environment:\n      DB_PASSWORD: hunter22\n",
		"app/.env":                  "TZ=UTC\nDB=hunter22\n",
		"app/data/config.yaml":      "port: 80\napi_key: hunter22\n",
		"app/data/sub/app.ini":      "[db]\npassword = hunter22\n",
		"app/data/db.sqlite":        "hunter22",
		"app/data/secret.json":      `{"a":"hunter22"}`,
		"app/data/.ssh/config.yml":  "hunter22",
		"app/data/a/b/c/d/deep.yml": "hunter22",
		"other/other.yml":           "hunter22",
	} {
		f := filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(f), 0o755)
		if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(dir, "app/data")
	os.Symlink(filepath.Join(dir, "other/other.yml"), filepath.Join(data, "out.yml"))
	os.Symlink("secret.json", filepath.Join(data, "in.yml"))
	os.Symlink(filepath.Join(dir, "other"), filepath.Join(data, "outdir"))
	return dir, map[string]any{
		"Config": map[string]any{"Labels": map[string]string{
			"com.docker.compose.project.working_dir":  filepath.Join(dir, "app"),
			"com.docker.compose.project.config_files": filepath.Join(dir, "app/compose.yml")}},
		"Mounts": []any{
			map[string]any{"Type": "bind", "Source": data}, map[string]any{"Type": "bind", "Source": "/"},
			map[string]any{"Type": "bind", "Source": "/etc"}, map[string]any{"Type": "bind", "Source": "/etc/ssh"},
			map[string]any{"Type": "bind", "Source": "/proc/1"}, map[string]any{"Type": "tmpfs", "Source": ""}},
	}
}

func TestLookFiles(t *testing.T) {
	dir, in := appDir(t)
	a := lookAgent()
	a.Docker = dockerStub(t, in, nil)
	var out agentproto.LookFiles
	if err := ask(t, a, "look.files", agentproto.LookFilesArgs{Container: "app"}, &out); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range out.Files {
		rel, _ := filepath.Rel(dir, f.Path)
		got = append(got, f.Kind+" "+rel)
		var one agentproto.LookFile
		if err := ask(t, a, "look.file", agentproto.LookFilesArgs{Container: "app", Path: f.Path}, &one); err != nil {
			t.Errorf("%s is listed but: %v", rel, err)
		}
		if one.Content == "" || strings.Contains(one.Content, "hunter") {
			t.Errorf("%s: %q", rel, one.Content)
		}
	}
	slices.Sort(got)
	want := []string{"compose app/compose.yml", "config app/data/config.yaml", "config app/data/sub/app.ini", "env app/.env"}
	if !slices.Equal(got, want) {
		t.Errorf("listed %v", got)
	}
	if len(out.Skipped) != 4 {
		t.Errorf("skipped %v", out.Skipped)
	}
	for _, p := range []string{"/etc/passwd", "/etc/ssh/sshd_config", dir + "/other/other.yml", dir + "/app/data/out.yml", dir + "/app/data/in.yml", dir + "/app/data/outdir/other.yml",
		dir + "/app/data/../../other/other.yml", dir + "/app/data/db.sqlite", dir + "/app/data/secret.json", dir + "/app/data/.ssh/config.yml", dir + "/app/data/a/b/c/d/deep.yml", dir + "/app/data", ""} {
		var one agentproto.LookFile
		if err := ask(t, a, "look.file", agentproto.LookFilesArgs{Container: "app", Path: p, Compose: []string{p}, Mounts: []string{"/etc", dir}}, &one); err == nil {
			t.Errorf("%s was read: %q", p, one.Content)
		}
	}
}

// Without Docker of its own the agent believes the hub only inside compose.roots.
func TestLookFilesByTheHubsWord(t *testing.T) {
	dir, _ := appDir(t)
	q := agentproto.LookFilesArgs{Container: "app", Compose: []string{dir + "/app/compose.yml", dir + "/other/other.yml", "/etc/passwd"}, Mounts: []string{dir + "/app/data", dir + "/other", "/etc/apt"}}
	a := lookAgent()
	if err := ask(t, a, "look.files", q, nil); err == nil || !strings.Contains(err.Error(), "compose.roots") {
		t.Errorf("without roots: %v", err)
	}
	a.Cfg.Compose.Roots = []string{dir + "/app"}
	var out agentproto.LookFiles
	if err := ask(t, a, "look.files", q, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Files) != 3 || len(out.Skipped) != 4 {
		t.Errorf("%+v", out)
	}
	q.Path = dir + "/other/other.yml"
	if err := ask(t, a, "look.file", q, nil); err == nil {
		t.Error("read outside compose.roots")
	}
}

type failingJournal struct {
	io.Reader
	why string
}

func (j failingJournal) Close() error { return errors.New(j.why) }

func TestJournalErrorsSayWhatToDo(t *testing.T) {
	a := lookAgent()
	line := `{"__REALTIME_TIMESTAMP":"1000000","MESSAGE":"mine"}` + "\n"
	a.look.Journal = func(context.Context, []string) (io.ReadCloser, error) {
		return nil, &exec.Error{Name: "journalctl", Err: exec.ErrNotFound}
	}
	if err := ask(t, a, "look.logs", agentproto.LookLogsArgs{Source: "system"}, nil); err == nil || !strings.Contains(err.Error(), "has no journalctl") {
		t.Error(err)
	}
	const hint = "Hint: You are currently not seeing messages from other users and the system."
	for why, want := range map[string]string{
		hint: "systemd-journal group", "No journal files were opened due to insufficient permissions.": "systemd-journal group",
		"No journal files were found.": "keeps no journal",
		"Specifying boot ID or boot offset has no effect, no persistent journal was found.": "Storage=persistent",
		"Data from the specified boot (-1) is not available: No such boot ID in journal":    "Storage=persistent",
		"No journal boot entry found from the specified boot offset (-1).":                  "Storage=persistent",
	} {
		a.look.Journal = func(context.Context, []string) (io.ReadCloser, error) {
			return failingJournal{strings.NewReader(""), why}, nil
		}
		if err := ask(t, a, "look.logs", agentproto.LookLogsArgs{Source: "system", Boot: "previous"}, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", why, err)
		}
	}
	a.look.Journal = func(context.Context, []string) (io.ReadCloser, error) {
		return failingJournal{strings.NewReader(line), hint}, nil
	}
	var out agentproto.LookLogs
	if err := ask(t, a, "look.logs", agentproto.LookLogsArgs{Source: "system"}, &out); err != nil || len(out.Lines) != 1 || !strings.Contains(out.Note, "systemd-journal group") {
		t.Errorf("%+v %v", out, err)
	}
}

// Newest first, as journalctl gives them: the end of the key comes before its start.
func TestAKeyOverSeveralJournalLines(t *testing.T) {
	a := lookAgent()
	body := strings.Repeat("QUJDREVG", 8)
	entry := func(process, s string) string {
		return `{"__REALTIME_TIMESTAMP":"1000000","SYSLOG_IDENTIFIER":"` + process + `","MESSAGE":"` + s + `"}`
	}
	begin, end := "-----BEGIN RSA PRIVATE "+"KEY-----", "-----END RSA PRIVATE "+"KEY-----"
	a.look.Journal, _ = fakeJournal(entry("app", "after"), entry("app", end), entry("other", "hello"), entry("app", body), entry("app", body), entry("app", begin), entry("app", "before"))
	var out agentproto.LookLogs
	for _, text := range []string{"", "qujd"} {
		if err := ask(t, a, "look.logs", agentproto.LookLogsArgs{Source: "system", Text: text}, &out); err != nil {
			t.Fatal(err)
		}
		if s := fmt.Sprint(out.Lines); strings.Contains(s, body) || text == "" && (!strings.Contains(s, "hello") || !strings.Contains(s, "before") || !strings.Contains(s, "after")) {
			t.Errorf("%q: %s", text, s)
		}
	}
}
