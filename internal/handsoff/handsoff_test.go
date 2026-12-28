package handsoff

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/farravid/farranest/internal/store"
)

// lab: machine 1 (local, monitor 1) runs gluetun, qbit (through gluetun's
// network), db and app (needs db); machine 2 is a guest of the node machine 3.
// Service 1 is app's, with monitor 2.
func lab(t *testing.T) *Marks {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, q := range []string{
		`INSERT INTO monitors(id,config,created_at) VALUES(1,'{"name":"nas","type":"agent"}',0),(2,'{"name":"App","type":"http","serviceId":1}',0),(3,'{"name":"node","type":"agent"}',0)`,
		`INSERT INTO machines(id,name,local,monitor_id,status_since,created_at) VALUES(1,'nas',1,1,0,0),(2,'guest',0,NULL,0,0),(3,'node',0,3,0,0)`,
		`INSERT INTO services(id,name,source,source_ref,monitor_id,created_at) VALUES(1,'App','docker','media/app',2,0),(2,'Other','manual','',NULL,0)`,
		`INSERT INTO homelab_state(id,version,graph,built_at) VALUES(1,1,'{"edges":[{"from":"ctr:1:app","to":"ctr:1:db","kind":"depends_on"}]}',0)`,
		`INSERT INTO proxmox_links(machine_id,parents,guest) VALUES(2,'[3]','qemu/101')`,
		`INSERT INTO tasks(id,machine_id,name,def,version,updated_by,updated_at) VALUES(7,1,'clean','{}',1,'sam',0)`,
		`INSERT INTO incidents(id,monitor_id,started_at,status,cause) VALUES(9,2,0,'down','')`,
	} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return &Marks{DB: st.DB, Containers: func() []Container {
		return []Container{
			{ID: "1:gluetun", MachineID: 1, Name: "gluetun", Local: true},
			{ID: "1:qbit", MachineID: 1, Name: "qbit", NetworkMode: "container:gluetun", Local: true},
			{ID: "1:db", MachineID: 1, Name: "db", Local: true},
			{ID: "1:app", MachineID: 1, Name: "app", Project: "media", Service: "app", Local: true},
			{ID: "2:web", MachineID: 2, Name: "web"},
		}
	}}
}

func TestTouchedReachesWhatSustainsIt(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		kind, ref string
		held      []string
		free      []string
	}{
		{"service", "1", []string{"service:1", "monitor:2", "container:1:app", "container:1:db", "machine:1", "task:7", "incident:9", "named:app", "unit:1:docker.service"},
			[]string{"service:2", "container:1:qbit", "container:2:web", "machine:2", "monitor:1"}},
		{"container", "1:qbit", []string{"container:1:qbit", "container:1:gluetun", "machine:1"}, []string{"container:1:app", "service:1", "container:2:web"}},
		{"machine", "2", []string{"machine:2", "container:2:web", "guest:qemu/101", "machine:3"}, []string{"machine:1", "container:1:app", "monitor:2"}},
		{"monitor", "2", []string{"monitor:2", "service:1", "container:1:app", "machine:1"}, []string{"monitor:3", "container:1:qbit", "machine:3"}},
	} {
		m := lab(t)
		if err := m.Set(ctx, c.kind, c.ref, "sam"); err != nil {
			t.Fatal(err)
		}
		for _, k := range append(c.held, Unknown) {
			if got := m.Touched(ctx, []string{k}); got == nil || got.Kind != c.kind {
				t.Errorf("%s:%s marked, changing %s: %+v", c.kind, c.ref, k, got)
			}
		}
		for _, k := range c.free {
			if got := m.Touched(ctx, []string{k}); got != nil {
				t.Errorf("%s:%s marked, changing %s is held", c.kind, c.ref, k)
			}
		}
	}
}

func TestMarks(t *testing.T) {
	m, ctx := lab(t), context.Background()
	if m.Touched(ctx, []string{Unknown}) != nil {
		t.Fatal("nothing is marked")
	}
	for _, r := range [][2]string{{"service", "99"}, {"container", "1:nope"}, {"task", "7"}, {"machine", "1 "}} {
		if err := m.Set(ctx, r[0], r[1], "sam"); !errors.Is(err, ErrNotFound) {
			t.Errorf("%v: %v", r, err)
		}
	}
	m.Set(ctx, "service", "1", "sam")
	m.Set(ctx, "service", "1", "alex")
	if l, _ := m.List(ctx); len(l) != 1 || l[0].Name != "App" || l[0].By != "sam" {
		t.Fatalf("%+v", l)
	}
	if m.Remove(ctx, "service", "1") != nil || !errors.Is(m.Remove(ctx, "service", "1"), ErrNotFound) {
		t.Fatal("removing")
	}
	// A protection that can't be read holds.
	m.DB.Close()
	if m.Touched(ctx, []string{"service:2"}) == nil {
		t.Fatal("the marks could not be read and the change went on")
	}
}

func TestActionNamesWhatItChanges(t *testing.T) {
	m, ctx := lab(t), context.Background()
	m.Set(ctx, "container", "1:app", "sam")
	for target, params := range map[string]string{
		"update:1:app": `{}`, "container:1:app": `{}`, "service:1": `{}`, "monitor:2": `{}`,
		"incident:9": `{"runbookId":"restart","target":"1:app","monitorId":3}`, "incident:8": `{"taskId":7}`,
		"incident:7": `{"machineId":1,"unit":"docker.service"}`, "incident:6": `{"monitorId":2}`, "incident:5": `{}`,
	} {
		if m.Touched(ctx, Action(target, json.RawMessage(params))) == nil && target != "service:1" && target != "monitor:2" && target != "incident:6" {
			t.Errorf("%s %s is not held", target, params)
		}
	}
	for target, params := range map[string]string{"update:2:web": `{}`, "device:4": `{}`, "discovered:1": `{}`, "incident:1": `{"target":"2:web","monitorId":3}`} {
		if m.Touched(ctx, Action(target, json.RawMessage(params))) != nil {
			t.Errorf("%s %s is held", target, params)
		}
	}
}
