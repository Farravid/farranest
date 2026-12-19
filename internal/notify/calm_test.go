package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// hookServer records the event ids the webhook gets.
func hookServer(t *testing.T) (*httptest.Server, chan string) {
	got := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Title string }
		json.NewDecoder(r.Body).Decode(&m)
		got <- m.Title
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func titles(ms []ntfyMsg) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Title)
	}
	return strings.Join(out, "|")
}

// An acknowledged incident sends nothing more to people, but its recovery
// still does, and the webhook keeps getting everything.
func TestMutedIncidentReachesOnlyTheWebhook(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ntfy, got := ntfyServer(t)
	hook, hooks := hookServer(t)
	set := testSettings(t, func(a *settings.All) {
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: ntfy.URL, Topic: "t"}
		a.Notifications.Webhook = settings.Webhook{Enabled: true, URL: hook.URL}
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.Muted = func(ids []int64) bool { return ids[0] == 7 }
	go d.Run(ctx)
	d.Send(Notification{Kind: "flapping", Title: "Flapping: db", Severity: SeverityWarning, Event: "alert.opened", AlertIDs: []int64{7}})
	d.Send(Notification{Kind: "down", Title: "Down: web", Severity: SeverityCritical, Event: "alert.opened", AlertIDs: []int64{8}})
	d.Send(Notification{Kind: "recovered", Title: "Recovered: db", Severity: SeverityInfo, Event: "alert.resolved", AlertIDs: []int64{7}})
	if got := titles(collect(got, 1500*time.Millisecond)); got != "Down: web|Recovered: db" {
		t.Errorf("ntfy got %q", got)
	}
	if n := len(collect(hooks, 200*time.Millisecond)); n != 3 {
		t.Errorf("webhook got %d notices, want 3", n)
	}
}

func quietNow(a *settings.All, on bool) {
	now := time.Now().UTC()
	a.General.Timezone = "Etc/UTC"
	a.Notifications.Quiet = settings.QuietHours{Enabled: on, From: now.Add(-time.Hour).Format("15:04"), To: now.Add(time.Hour).Format("15:04")}
}

// During quiet hours only critical notices reach people; the rest go out as
// one summary when the hours end, also after a restart in between.
func TestQuietHoursHoldAndSummarize(t *testing.T) {
	ntfy, got := ntfyServer(t)
	hook, hooks := hookServer(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	set := testSettings(t, func(a *settings.All) {
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: ntfy.URL, Topic: "t"}
		a.Notifications.Webhook = settings.Webhook{Enabled: true, URL: hook.URL}
		quietNow(a, true)
	})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	start := func() (*Dispatcher, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		d := NewDispatcher(set, outbound.New(), false, log)
		d.Store, d.tick = st, 50*time.Millisecond
		go d.Run(ctx)
		return d, cancel
	}
	d, stop := start()
	d.Send(Notification{Kind: "degraded", Title: "Degraded: web", Severity: SeverityWarning})
	d.Send(Notification{Kind: "down", Title: "Down: db", Severity: SeverityCritical})
	d.Send(Notification{Kind: "update.succeeded", Title: "Updated: wiki", Severity: SeverityInfo})
	if got := titles(collect(got, time.Second)); got != "Down: db" {
		t.Errorf("during quiet hours ntfy got %q, want only the critical", got)
	}
	if n := len(collect(hooks, 200*time.Millisecond)); n != 3 {
		t.Errorf("webhook got %d notices, want 3 (quiet hours are for people)", n)
	}
	stop()

	set.Update(context.Background(), func(a *settings.All) error { quietNow(a, false); return nil })
	_, stop = start()
	defer stop()
	ms := collect(got, time.Second)
	if len(ms) != 1 || ms[0].Title != "Quiet hours are over: 2 notices" || !strings.Contains(ms[0].Message, "Degraded: web") || !strings.Contains(ms[0].Message, "Updated: wiki") {
		t.Fatalf("after quiet hours ntfy got %+v, want one summary of the two held notices", ms)
	}
	if n := len(collect(hooks, 300*time.Millisecond)); n != 0 {
		t.Errorf("webhook got the summary too (%d)", n)
	}
}

func TestMaintenanceNoticesCanBeTurnedOff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ntfy, got := ntfyServer(t)
	set := testSettings(t, func(a *settings.All) {
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: ntfy.URL, Topic: "t"}
		a.Notifications.MaintenanceNotices = false
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go d.Run(ctx)
	d.Send(Notification{Kind: "maintenance.started", Title: "Maintenance started: NAS", Severity: SeverityInfo})
	d.Send(Notification{Kind: "down", Title: "Down: db", Severity: SeverityCritical})
	if got := titles(collect(got, time.Second)); got != "Down: db" {
		t.Errorf("ntfy got %q", got)
	}
}

// Quiet hours hold by the routing severity: the recovery of a critical
// outage goes out at once, like the outage did.
func TestQuietHoursPassCriticalRecoveries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ntfy, got := ntfyServer(t)
	set := testSettings(t, func(a *settings.All) {
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: ntfy.URL, Topic: "t"}
		quietNow(a, true)
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go d.Run(ctx)
	d.Send(Notification{Kind: "recovered", Title: "Recovered: db", Severity: SeverityInfo, RouteSeverity: SeverityCritical})
	if got := titles(collect(got, time.Second)); got != "Recovered: db" {
		t.Errorf("ntfy got %q, want the recovery of a critical outage", got)
	}
}

// A long night keeps the first notices, a count and the highest severity,
// not every notice.
func TestHeldNoticesAreCapped(t *testing.T) {
	var h heldNotices
	for i := range 25 {
		sev := SeverityInfo
		if i == 22 {
			sev = SeverityWarning
		}
		h.add(Notification{Title: fmt.Sprintf("Updated: app%d", i), Severity: sev})
	}
	if len(h.First) != heldShown || h.Count != 25 || h.Max != SeverityWarning {
		t.Fatalf("held %d notices, count %d, max %q", len(h.First), h.Count, h.Max)
	}
	d := NewDispatcher(testSettings(t, func(*settings.All) {}), outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	n := d.summary(h)
	if n.Title != "Quiet hours are over: 25 notices" || !strings.HasSuffix(n.Message, "And 5 more.") || n.Effective() != SeverityWarning {
		t.Errorf("summary %q / %q routed %q", n.Title, n.Message, n.Effective())
	}
}
