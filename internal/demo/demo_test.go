package demo

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// demoAPI answers the pilot's reads from the seeded database and the
// simulated Docker, as the hub's API would.
type demoAPI struct {
	t    *testing.T
	st   *store.Store
	host *host
}

func (a demoAPI) Do(ctx context.Context, _ caller.Caller, method, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	var out any = []any{}
	switch {
	case method != "GET":
		out = map[string]any{}
	case path == "/api/v1/services":
		rows, err := a.st.DB.QueryContext(ctx, `SELECT id, name, source, source_ref FROM services WHERE archived_at IS NULL`)
		if err != nil {
			a.t.Fatal(err)
		}
		var list []map[string]any
		for rows.Next() {
			var id int64
			var name, src, ref string
			rows.Scan(&id, &name, &src, &ref)
			list = append(list, map[string]any{"id": id, "name": name, "source": src, "sourceRef": ref})
		}
		rows.Close()
		out = list
	case strings.HasPrefix(path, "/api/v1/monitors"):
		rows, err := a.st.DB.QueryContext(ctx, `SELECT id, config, state FROM monitors`)
		if err != nil {
			a.t.Fatal(err)
		}
		var list []map[string]any
		for rows.Next() {
			var id int64
			var cfg, state string
			rows.Scan(&id, &cfg, &state)
			var c struct {
				Type      string `json:"type"`
				Target    string `json:"target"`
				ServiceID *int64 `json:"serviceId"`
			}
			var s struct {
				Status string    `json:"status"`
				Since  time.Time `json:"since"`
			}
			json.Unmarshal([]byte(cfg), &c)
			json.Unmarshal([]byte(state), &s)
			list = append(list, map[string]any{"id": id, "type": c.Type, "target": c.Target, "serviceId": c.ServiceID, "status": s.Status, "statusSince": s.Since})
		}
		rows.Close()
		out = list
	case path == "/api/v1/containers":
		cs, _ := a.host.Snapshot(ctx)
		out = cs
	}
	b, _ := json.Marshal(out)
	return 200, b, nil
}

// The demo's services and its simulated Docker tell the same story: after
// GoneAfter the pilot proposes to archive only Mealie, whose removal the
// demo shows on purpose, and nothing else.
func TestDemoPilotArchivesOnlyWhatIsGone(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if ok, err := Seed(ctx, st.DB, set, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	clock := now
	p := &pilot.Pilot{DB: st.DB, Doer: demoAPI{t, st, newHost(now)}, Now: func() time.Time { return clock },
		Settings: func() settings.Pilot { return set.Get().Pilot },
		ProxyHosts: func() map[string]bool {
			out := map[string]bool{}
			for _, r := range demoRoutes {
				out[r.Host] = true
			}
			return out
		}}
	p.Init()
	p.DetectGone(ctx)
	clock = now.Add(pilot.GoneAfter + time.Minute)
	p.DetectGone(ctx)

	rows, err := st.DB.QueryContext(ctx, `SELECT target FROM pilot_actions WHERE action=?`, pilotgate.MonitorsArchive)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var target string
		rows.Scan(&target)
		got = append(got, target)
	}
	rows.Close()
	if mealie := byName("Mealie"); !slices.Equal(got, []string{"service:26"}) || mealie.behaviour != "retired" || profiles[25] != *mealie {
		t.Fatalf("archive proposals: %v, want only Mealie's service:26", got)
	}
}

// What discovery found and nobody added yet exists where it says, so
// accepting it doesn't lead to an archive proposal minutes later.
func TestDemoDiscoveredExists(t *testing.T) {
	now := time.Now()
	refs := map[string]bool{}
	cs, _ := newHost(now).Snapshot(context.Background())
	for _, c := range cs {
		refs[*c.ComposeProject+"/"+*c.ComposeService] = true
	}
	units := map[string]bool{}
	for _, u := range newAgent(now).units {
		units[u.Name] = true
	}
	hosts := map[string]bool{}
	for _, r := range demoRoutes {
		hosts[r.Host] = true
	}
	for _, d := range demoDiscovered {
		ok := map[string]bool{"docker": refs[d.ref], "systemd": units[d.ref], discovery.ProxySource: hosts[d.ref]}[d.src]
		if !ok {
			t.Errorf("%s: %s %s is not in the demo", d.name, d.src, d.ref)
		}
	}
}

// tower runs Ubuntu: its disks are Linux mounts, not drive letters.
func TestDemoTowerHasLinuxMounts(t *testing.T) {
	off := time.Now()
	m, ok := towerMetrics(off)(off.Add(-time.Minute))
	if !ok || len(m.Disks) == 0 {
		t.Fatal("tower reports no disks before switching off")
	}
	for _, d := range m.Disks {
		if !strings.HasPrefix(d.Mount, "/") {
			t.Errorf("mount %q is not a Linux path", d.Mount)
		}
	}
}
