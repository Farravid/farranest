package httpapi

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/backup"
	"github.com/farravid/farranest/internal/configfile"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/network"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/proxmox"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/runbooks"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/statuspage"
	"github.com/farravid/farranest/internal/updates"
)

// Every tool that reads what the web shows answers through the real API.
func TestReadToolsAgainstTheAPI(t *testing.T) {
	const mac = "b8:27:eb:00:00:01"
	var local int64
	var netw *network.Service
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
		s.Review = review.New(s.Store.DB, s.Hub)
		f := &fleet.Fleet{DB: s.Store.DB, Hub: s.Hub, Audit: s.Audit, Review: s.Review, Engine: s.Engine, Box: mustBox(), Log: s.Log, Host: &fakeHost{state: "running"}}
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
		// hostLoop creates the local machine and takes the first snapshot.
		for i := 0; i < 100 && len(f.Containers(0)) == 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		s.Fleet, local = f, f.LocalID()
		netw = &network.Service{DB: s.Store.DB, Hub: s.Hub, Notify: s.Notify, Review: s.Review, Audit: s.Audit, Settings: s.Settings,
			Log: quiet, PublicURL: func() string { return "" }}
		if err := netw.Start(ctx); err != nil {
			t.Fatal(err)
		}
		s.Network = netw
		s.Proxmox = &proxmox.Service{DB: s.Store.DB, Settings: s.Settings, Out: s.Out, Engine: s.Engine, Hub: s.Hub, Log: s.Log,
			NewSource: func(settings.Proxmox, string) (proxmox.Source, error) { return stubPVE{}, nil }}
		s.Updates = &updates.Manager{DB: s.Store.DB, Settings: func() settings.Updates { return s.Settings.Get().Updates }, Publish: s.Hub.Publish, Review: s.Review}
		s.Agents = &perfiles.Store{DB: s.Store.DB}
		s.Backup = &backup.Auto{DB: s.Store.DB, DataDir: t.TempDir(), Version: "1.0.0", Box: s.Settings.Box, Log: s.Log,
			Conf: func() settings.SelfBackup { return s.Settings.Get().SelfBackup }}
		sp, err := statuspage.New(&statuspage.Server{Addr: "127.0.0.1:0", DB: s.Store.DB, Views: s.Engine.Views, Settings: s.Settings.Get, Log: s.Log}, os.DirFS("../.."))
		if err != nil {
			t.Fatal(err)
		}
		s.StatusPage = sp
		t.Cleanup(sp.Close)
		s.ConfigFile = &configfile.Service{Store: s.Store, Engine: s.Engine, Settings: s.Settings, Notify: s.Notify.Send, Audit: s.Audit, Hub: s.Hub,
			Log: quiet, Machines: func() []configfile.Machine { return nil }}
		// As cmd/farranest mounts them.
		rn := &runbooks.Runner{DB: s.Store.DB, Doer: s, Log: quiet}
		for _, r := range rn.Routes() {
			s.AddRoutes(Route{Method: r.Method, Path: r.Path, Scopes: r.Scopes, OperationID: r.OperationID, Handle: r.Handler})
		}
		p := &pilot.Pilot{DB: s.Store.DB, Doer: s, Audit: s.Audit, Log: quiet, Settings: runningPilot}
		p.Init()
		for _, r := range p.Routes() {
			s.AddRoutes(Route{Method: r.Method, Path: r.Path, Scopes: []string{r.Scope}, OperationID: r.OperationID, Handle: r.Handler})
		}
	})
	c.setup()
	a := newAssistant(c)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := c.srv.Store.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := netw.Ingest(context.Background(), agentproto.ScanResult{Devices: []agentproto.ScanDevice{{MAC: mac, IP: "192.0.2.13", Via: []string{"arp"}}}}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO update_runs(id,container_id,state,started_at,data) VALUES(1,'1:web','failed',1,?)`,
		`{"id":1,"containerId":"1:web","name":"web","state":"failed","steps":[{"name":"pull","status":"failed","message":"no such image"}]}`)
	exec(`INSERT INTO backup_repos(id,machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(1,?,?,?,?,?,?,?,?)`,
		local, "Disk", "/mnt/disk/repo", "/root/pw", "[]", "", "sam", 1)
	exec(`INSERT INTO tasks(id,machine_id,name,def,version,updated_by,updated_at) VALUES(1,?,?,?,1,'sam',1)`, local, "nightly", `{"name":"nightly","script":"echo ok"}`)
	exec(`INSERT INTO task_versions(task,version,def,by,at) VALUES(1,1,?,'sam',1)`, `{"name":"nightly","script":"echo ok"}`)
	mon := a.do("create_monitor", map[string]any{"name": "Router", "type": "ping", "target": "192.0.2.1"})["id"]
	a.do("open_maintenance", map[string]any{"monitorIds": []any{mon}, "minutes": 10, "reason": "cabling"})

	if out := c.raw("PUT", "/api/v1/machines/"+strconv.FormatInt(local, 10)+"/thresholds",
		[]map[string]any{{"metric": "cpu", "above": 90, "window": 5, "severity": "warning", "enabled": true}}); !strings.Contains(out, `"cpu"`) {
		t.Fatalf("thresholds: %s", out)
	}
	section := func(s string) map[string]any { return map[string]any{"section": s} }
	for _, x := range []struct {
		tool string
		args map[string]any
		want string // a piece of the answer
	}{
		{"get_proxmox", nil, `"guests"`},
		{"get_thresholds", map[string]any{"machineId": local}, `"metric"`},
		{"get_settings", section("general"), `"general"`},
		{"get_settings", section("network"), `"subnets"`},
		{"get_settings", section("updates"), `"defaultMode"`},
		{"get_settings", section("discovery"), `"kind"`},
		{"get_settings", section("config_file"), `"enabled"`},
		{"get_settings", section("outbound"), `[`},
		{"get_settings", section("new_version"), `"enabled"`},
		{"get_settings", section("scanner"), `"connected"`},
		{"get_status_page", nil, `"items"`},
		{"get_self_backup", nil, `"dir"`},
		{"list_update_runs", map[string]any{"container": "1:web", "limit": 5}, `"no such image"`},
		{"get_update_run", map[string]any{"runId": 1}, `"no such image"`},
		{"list_maintenance", nil, `"cabling"`},
		{"get_device_timeline", map[string]any{"mac": mac, "days": 1}, `"periods"`},
		{"list_runbook_runs", map[string]any{"limit": 5}, `[]`},
		{"list_review", map[string]any{"all": true}, `[`},
		{"get_repo", map[string]any{"repoId": 1}, `"Disk"`},
		{"get_task_version", map[string]any{"taskId": 1, "version": 1}, `"echo ok"`},
		{"get_agent_history", map[string]any{"agentId": perfiles.All[0].ID, "limit": 3}, `[]`},
		{"get_agent_history", map[string]any{"agentId": perfiles.All[0].ID, "part": "version"}, `"criteria"`},
		{"get_pilot_digest", map[string]any{"period": "week"}, `"period": "week"`},
	} {
		if res := a.raw(x.tool, x.args); res.IsError || !strings.Contains(res.Text, x.want) {
			t.Errorf("%s %v: want %s in %s", x.tool, x.args, x.want, res.Text)
		}
	}
	// There is no fix for that run: the route says so.
	if res := a.raw("get_update_run", map[string]any{"runId": 1, "part": "fix"}); !res.IsError || !strings.Contains(res.Text, "no fix") {
		t.Errorf("fix: %s", res.Text)
	}
}
