package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

func TestWebhookPayloadForAgents(t *testing.T) {
	c := newServer(t)
	c.setup()
	ctx := context.Background()
	c.srv.Settings.Update(ctx, func(a *settings.All) error { a.General.PublicURL = "https://farranest.home.arpa"; return nil })
	resp, out := c.do("POST", "/api/v1/services", map[string]any{"name": "Paperless", "url": "https://papeles.home.arpa", "createMonitor": true}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("service: %d %v", resp.StatusCode, out)
	}
	mid := int64(out["monitorId"].(float64))
	cfg, _, _ := c.srv.Engine.Snapshot(mid)
	cfg.Retries = 1
	if _, err := c.srv.Engine.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	c.srv.Engine.Apply(mid, uptime.Observation{At: t0, Outcome: uptime.OutcomeFail, Message: "Página de acceso de Authelia"})
	incs, _ := uptime.Incidents(ctx, c.srv.Store.DB, mid, 1)
	if len(incs) != 1 || incs[0].Kind != "down" {
		t.Fatalf("incident: %+v", incs)
	}
	iid := incs[0].ID

	evs := c.srv.AlertPayloads(ctx, notify.Notification{Event: "alert.opened", AlertIDs: []int64{iid}})
	if len(evs) != 1 {
		t.Fatalf("events: %d", len(evs))
	}
	var p map[string]any
	json.Unmarshal(evs[0].Body, &p)
	for _, k := range []string{"version", "event", "alertId", "kind", "severity", "status", "since", "resolvedAt", "durationSeconds", "service", "monitor", "summary", "lastChecks", "logTail", "untrusted", "links"} {
		if _, ok := p[k]; !ok {
			t.Fatalf("payload lacks %q: %s", k, evs[0].Body)
		}
	}
	if p["event"] != "alert.opened" || p["alertId"].(float64) != float64(iid) || p["severity"] != "critical" || p["resolvedAt"] != nil {
		t.Fatalf("opened payload: %s", evs[0].Body)
	}
	if p["service"].(map[string]any)["name"] != "Paperless" {
		t.Fatalf("service: %v", p["service"])
	}
	links := p["links"].(map[string]any)
	if links["alert"] != "https://farranest.home.arpa/api/v1/incidents/"+itoa(int(iid)) {
		t.Fatalf("links: %v", links)
	}

	// Delivery: signed body and a stable event id.
	var mu sync.Mutex
	var gotSig, gotID string
	var gotBody []byte
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotSig, gotID = r.Header.Get("X-Farranest-Signature"), r.Header.Get("X-Farranest-Event-Id")
		gotBody, _ = io.ReadAll(r.Body)
	}))
	defer hook.Close()
	wh := &notify.Webhook{URL: hook.URL, Secret: "s3cr3t", Out: c.srv.Out, Build: c.srv.AlertPayloads}
	if err := wh.Send(ctx, notify.Notification{Event: "alert.opened", AlertIDs: []int64{iid}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if gotSig != notify.Sign("s3cr3t", gotBody) || gotID != itoa(int(iid))+"-opened" {
		t.Fatalf("signature %q id %q", gotSig, gotID)
	}
	mu.Unlock()

	// Recovery closes the incident; the resolved event carries the same alertId.
	c.srv.Engine.Apply(mid, uptime.Observation{At: t0.Add(5 * time.Minute), Outcome: uptime.OutcomeOK, Message: "ok"})
	evs = c.srv.AlertPayloads(ctx, notify.Notification{Event: "alert.resolved", AlertIDs: []int64{iid}})
	json.Unmarshal(evs[0].Body, &p)
	if p["event"] != "alert.resolved" || p["resolvedAt"] == nil || p["status"] != "up" || p["severity"] != "info" || p["durationSeconds"].(float64) < 299 {
		t.Fatalf("resolved payload: %s", evs[0].Body)
	}

	// The incident is readable by an agent with a read key.
	key := c.newKey("hermes", []string{"read"}, false)
	code, inc := c.bearer(key, "GET", "/api/v1/incidents/"+itoa(int(iid)), nil)
	if code != 200 || inc["kind"] != "down" || inc["links"] == nil || inc["lastChecks"] == nil {
		t.Fatalf("GET incident: %d %v", code, inc)
	}
	if _, ok := inc["logTail"]; ok {
		t.Fatalf("logTail needs the logs scope")
	}
}

type captureNotifier struct {
	mu sync.Mutex
	ns []notify.Notification
}

func (c *captureNotifier) Send(n notify.Notification) {
	c.mu.Lock()
	c.ns = append(c.ns, n)
	c.mu.Unlock()
}

func TestEngineTagsNotificationsWithAlertIDs(t *testing.T) {
	c := newServer(t)
	c.setup()
	cap := &captureNotifier{}
	c.srv.Engine.Notifier = cap
	ctx := context.Background()
	v, err := c.srv.Engine.Create(ctx, uptime.Config{Name: "API", Type: "http", Target: "http://x.invalid", Retries: 1, Notify: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.srv.Engine.Apply(v.ID, uptime.Observation{At: now, Outcome: uptime.OutcomeFail, Message: "500"})
	c.srv.Engine.Apply(v.ID, uptime.Observation{At: now.Add(time.Minute), Outcome: uptime.OutcomeOK, Message: "ok"})
	cap.mu.Lock()
	defer cap.mu.Unlock()
	if len(cap.ns) != 2 || cap.ns[0].Event != "alert.opened" || cap.ns[1].Event != "alert.resolved" ||
		len(cap.ns[0].AlertIDs) != 1 || cap.ns[0].AlertIDs[0] != cap.ns[1].AlertIDs[0] || cap.ns[0].AlertIDs[0] == 0 {
		t.Fatalf("notifications: %+v", cap.ns)
	}
}
