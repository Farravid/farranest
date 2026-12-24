package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/uptime"
)

// A threshold's name says its limit, whoever changed it and whatever the
// machine was called when it was written.
func TestThresholdNameSaysItsLimit(t *testing.T) {
	l := newLab(t)
	id := l.thresholds()[0]["id"]
	named := func(what, prefix, limit string) {
		t.Helper()
		if n := l.thresholds()[0]["name"].(string); !strings.HasPrefix(n, prefix) || !strings.HasSuffix(n, limit) {
			t.Errorf("%s: name %q, want %s… %s", what, n, prefix, limit)
		}
	}
	patch := func(body map[string]any) {
		t.Helper()
		if resp, out := l.c.do("PATCH", fmt.Sprintf("/api/v1/monitors/%v", id), body, true); resp.StatusCode != 200 {
			t.Fatal(out)
		}
	}
	patch(map[string]any{"above": 50})
	named("limit edited on the monitor", "", "> 50 %")

	l.c.do("DELETE", fmt.Sprintf("/api/v1/monitors/%v", id), nil, true)
	l.do("edit_machine", map[string]any{"machineId": l.local, "name": "Atlas lab"})
	l.undo(fmt.Sprintf("monitor:%v", id))
	list := l.thresholds()
	list[0]["above"] = 60
	l.set(list)
	named("deleted, renamed, undone and saved", "Atlas lab · ", "> 60 %")

	patch(map[string]any{"name": "Mine"})
	patch(map[string]any{"above": 70})
	named("a person's name", "Mine", "Mine")
}

// The template that came back goes with the undo of a severity also after
// other thresholds were saved; one a person made does not.
func TestUndoingASeverityAfterAnotherSave(t *testing.T) {
	l := newLab(t)
	list := l.thresholds()
	was := len(list)
	list[0]["severity"] = "critical"
	l.set(list)
	e := l.lastChange(l.target)["id"]
	time.Sleep(3 * time.Millisecond)
	l.reading()
	list = l.thresholds()
	list[1]["above"] = 44
	l.set(list)
	l.undoEntry(e)
	if got := l.show(); len(got) != was {
		t.Errorf("want %d thresholds: %v", was, got)
	}
}

// Undoing a resume, a return from the archive or a new address leaves no
// incident of what is no longer checked.
func TestUndoingAResumeClosesTheIncident(t *testing.T) {
	for _, tc := range [][2]string{{"pause", "resume"}, {"archive", "recover"}} {
		t.Run(tc[1], func(t *testing.T) {
			c := newServer(t)
			c.setup()
			a := newAssistant(c)
			id := int64(a.do("create_monitor", map[string]any{"name": "Router", "type": "push", "interval": 86400})["id"].(float64))
			target := fmt.Sprintf("monitor:%d", id)
			a.do("set_monitor_state", map[string]any{"monitorId": id, "action": tc[0]})
			time.Sleep(2 * time.Millisecond)
			a.do("set_monitor_state", map[string]any{"monitorId": id, "action": tc[1]})
			a.checks(id, 0, 6, uptime.OutcomeFail)
			if a.openIncident(id) == 0 {
				t.Fatal("setup: no incident")
			}
			a.undo(target)
			if a.openIncident(id) != 0 {
				t.Error("open incident of a monitor that is not checked")
			}
			// Checked again, and still failing: a new outage.
			a.do("set_monitor_state", map[string]any{"monitorId": id, "action": tc[1]})
			a.checks(id, 10, 6, uptime.OutcomeFail)
			if a.openIncident(id) == 0 {
				t.Error("it fails and there is no incident")
			}
		})
	}
	t.Run("address", func(t *testing.T) {
		c := newServer(t)
		c.setup()
		a := newAssistant(c)
		id := int64(a.do("create_monitor", map[string]any{"name": "Router", "type": "ping", "target": "192.0.2.1", "interval": 86400})["id"].(float64))
		c.do("PATCH", fmt.Sprintf("/api/v1/monitors/%d", id), map[string]any{"target": "192.0.2.2"}, true)
		time.Sleep(200 * time.Millisecond)
		a.checks(id, 0, 6, uptime.OutcomeFail)
		a.undo(fmt.Sprintf("monitor:%d", id))
		v, _ := c.srv.Engine.View(id)
		if v.Status.Bad() || a.openIncident(id) != 0 {
			t.Errorf("the old address inherited the outage of the new one: %s, incident %d", v.Status, a.openIncident(id))
		}
	})
}

// A skipped version and a discarded proposal are undone from the audit log,
// and that undo can be undone.
func TestUndoingASkippedVersion(t *testing.T) {
	c, m, _ := newUpdatesServer(t)
	c.srv.Updates.Audit = auditTo(c.srv)
	ctx := context.Background()
	c.raw("PUT", "/api/v1/settings/updates", map[string]any{"enabled": true, "checkEveryMinutes": 360, "windows": []any{}, "minAgeDays": 0,
		"verifySeconds": 600, "deployTimeoutSeconds": 900, "defaultMode": "commit", "inPlace": true,
		"git": map[string]any{"url": "", "repos": []any{}}, "registries": []any{}, "releaseNotes": map[string]any{"github": false}})
	m.Check(ctx)
	skipped := func() string {
		t.Helper()
		it, _, err := m.Item(ctx, "1:paperless")
		if err != nil {
			t.Fatal(err)
		}
		return it.SkippedTag
	}
	c.do("PUT", "/api/v1/updates/1:paperless/policy", map[string]any{"kind": "semver", "constraint": ">=2.19", "auto": "patch", "minAgeDays": 0}, true)
	it, _, _ := m.Item(ctx, "1:paperless")
	if it.Available == nil {
		t.Fatalf("setup: nothing to skip: %+v", it)
	}
	tag := it.Available.Tag
	if resp, out := c.do("POST", "/api/v1/updates/1:paperless/skip", map[string]any{"tag": tag}, true); resp.StatusCode != 200 {
		t.Fatal(out)
	}
	undoNewest(t, c, "container:1:paperless")
	if got := skipped(); got != "" {
		t.Errorf("after the undo, %q is still skipped", got)
	}
	undoNewest(t, c, "container:1:paperless")
	if got := skipped(); got != tag {
		t.Errorf("after undoing the undo, skipped %q, want %q", got, tag)
	}
}

func TestUndoingADiscardedFix(t *testing.T) {
	c, m, nc := newFixServer(t)
	c.srv.Updates.Audit = auditTo(c.srv)
	ctx := context.Background()
	f, err := m.ProposeFix(ctx, nc.ID, updates.Actor{Name: "alex", Kind: "user"})
	if err != nil {
		t.Fatal(err)
	}
	target := fmt.Sprintf("update_fix:%d", f.ID)
	state := func() string {
		t.Helper()
		f, err := m.GetFix(ctx, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		return f.State
	}
	discard := func() {
		t.Helper()
		if resp, out := c.do("POST", fmt.Sprintf("/api/v1/updates/fixes/%d/discard", f.ID), nil, true); resp.StatusCode != 200 {
			t.Fatal(out)
		}
	}
	discard()
	undoNewest(t, c, target)
	if got := state(); got != "proposed" {
		t.Errorf("after the undo: %s", got)
	}
	undoNewest(t, c, target)
	if got := state(); got != "discarded" {
		t.Errorf("after undoing the undo: %s", got)
	}
	// With a newer proposal for the same update, the old one stays discarded.
	entry := lastEntry(t, c, target)
	if _, err := m.ProposeFix(ctx, nc.ID, updates.Actor{Name: "alex", Kind: "user"}); err != nil {
		t.Fatal(err)
	}
	if resp, _ := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", entry), nil, true); resp.StatusCode == 200 {
		t.Error("two proposals for one update")
	}
}

func auditTo(s *Server) func(context.Context, string, string, string, string, *audit.Undo) {
	return func(ctx context.Context, actor, action, target, summary string, undo *audit.Undo) {
		s.Audit.Record(ctx, actor, action, target, summary, undo)
	}
}

func lastEntry(t *testing.T, c *client, target string) int64 {
	t.Helper()
	l, err := c.srv.Audit.Find(context.Background(), audit.Filter{Target: target}, 1, 0)
	if err != nil || len(l) != 1 || !l[0].Undoable {
		t.Fatalf("no entry of %s to undo: %+v %v", target, l, err)
	}
	return l[0].ID
}

func undoNewest(t *testing.T, c *client, target string) {
	t.Helper()
	if resp, out := c.do("POST", fmt.Sprintf("/api/v1/audit/%d/undo", lastEntry(t, c, target)), nil, true); resp.StatusCode >= 300 {
		t.Fatal(out)
	}
}
