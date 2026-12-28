package httpapi

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/uptime"
)

func (c *client) scrape(token string) (int, string) {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.base+"/api/v1/metrics", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 && !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain; version=0.0.4") {
		c.t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	return resp.StatusCode, string(b)
}

var (
	promSample = regexp.MustCompile(`^([a-z_:][a-z0-9_:]*)(\{([a-z_]+="(\\.|[^"\\])*"(,[a-z_]+="(\\.|[^"\\])*")*)?\})? (-?[0-9.e+-]+|NaN|[+-]Inf)$`)
	promLabel  = regexp.MustCompile(`[{,]([a-z_]+)="`)
	promMeta   = regexp.MustCompile(`^# (HELP|TYPE) ([a-z_:][a-z0-9_:]*) .+$`)
)

func TestPrometheusMetrics(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	cpu := 12.5
	pressure := 6.25
	c.srv.Fleet.Ingest(context.Background(), local, agentproto.Metrics{MemPressurePct: &pressure, At: time.Now().UnixMilli(), CPU: agentproto.CPU{Pct: &cpu},
		Mem: agentproto.Mem{UsedBytes: 1 << 30, TotalBytes: 4 << 30}, Disks: []agentproto.Disk{{Mount: "/", UsedBytes: 10, TotalBytes: 100}}})
	read := c.newKey("prometheus", []string{"read"}, false)
	logs := c.newKey("logs-only", []string{"logs"}, false)
	if resp, m := c.do("POST", "/api/v1/monitors", map[string]any{"name": `Shop "web"`, "type": "push", "interval": 3600}, true); resp.StatusCode != 201 {
		t.Fatalf("monitor: %d %v", resp.StatusCode, m)
	}

	if code, _ := c.scrape(read); code != 404 {
		t.Fatalf("off by default: %d", code)
	}
	if resp, out := c.do("PUT", "/api/v1/settings/metrics", map[string]any{"enabled": true}, true); resp.StatusCode != 200 || out["metrics"].(map[string]any)["enabled"] != true {
		t.Fatalf("turn on: %d %v", resp.StatusCode, out)
	}
	if code, _ := c.scrape(""); code != 401 {
		t.Fatalf("no key: %d", code)
	}
	if code, _ := c.scrape(logs); code != 403 {
		t.Fatalf("a key without read: %d", code)
	}
	code, body := c.scrape(read)
	if code != 200 {
		t.Fatalf("scrape: %d %s", code, body)
	}

	typed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		if m := promMeta.FindStringSubmatch(line); m != nil {
			if m[1] == "TYPE" {
				if typed[m[2]] {
					t.Errorf("TYPE twice for %s", m[2])
				}
				typed[m[2]] = true
			}
			continue
		}
		m := promSample.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("not exposition format: %q", line)
			continue
		}
		if !typed[m[1]] {
			t.Errorf("sample before its TYPE: %q", line)
		}
	}
	for _, want := range []string{
		`,monitor="Shop \"web\"",type="push",status="unknown"} 1`,
		`,monitor="Shop \"web\"",type="push"} 0`,
		`farranest_machine_cpu_usage_ratio{machine_id="` + itoa(int(local)) + `",machine="`,
		`"} 0.125`,
		`farranest_machine_memory_total_bytes{`,
		`farranest_machine_memory_pressure_ratio{`,
		`"} 0.0625`,
		`,mount="/"} 100`,
		`state="running"} 1`,
		`state="other"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in\n%s", want, body)
		}
	}
	// The documented label set (prometheus.md, «Labels stay bounded»): a
	// container shows up only through its monitor, whose name is the
	// container's, so the series grow with the monitors and nothing else.
	allowed := map[string]bool{"version": true, "monitor_id": true, "monitor": true, "type": true, "status": true, "window": true,
		"machine_id": true, "machine": true, "mount": true, "state": true, "disk": true, "disk_id": true, "model": true,
		"plan_id": true, "plan": true, "known": true}
	for _, m := range promLabel.FindAllStringSubmatch(body, -1) {
		if !allowed[m[1]] {
			t.Errorf("undocumented label %q", m[1])
		}
	}
	if !strings.Contains(body, `,monitor="web",type="docker"}`) {
		t.Errorf("the container's monitor carries its name:\n%s", body)
	}
}

// A retired monitor (its container was removed) and one that is off with its
// machine are not outages: they have their state, and no up series that an
// alert on up == 0 would read as a failure.
func TestPrometheusRetiredAndOffMonitors(t *testing.T) {
	var b strings.Builder
	p := &promWriter{w: &b, seen: map[string]bool{}}
	(&Server{}).writeMonitors(p, []uptime.View{
		{Config: uptime.Config{ID: 1, Name: "web", Type: "docker"}, Status: uptime.StatusRetired},
		{Config: uptime.Config{ID: 2, Name: "nas", Type: "ping"}, Status: uptime.StatusOff},
		{Config: uptime.Config{ID: 3, Name: "shop", Type: "http"}, Status: uptime.StatusDown},
	})
	out := b.String()
	for _, want := range []string{
		`farranest_monitor_status{monitor_id="1",monitor="web",type="docker",status="retired"} 1`,
		`farranest_monitor_status{monitor_id="2",monitor="nas",type="ping",status="off"} 1`,
		`farranest_monitor_up{monitor_id="3",monitor="shop",type="http"} 0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, `farranest_monitor_up{monitor_id="1"`) || strings.Contains(out, `farranest_monitor_up{monitor_id="2"`) {
		t.Errorf("up published for a retired or off monitor:\n%s", out)
	}
}

// Two disks on the same device over time are two series: disk_id tells them apart.
func TestPrometheusDiskID(t *testing.T) {
	var b strings.Builder
	p := &promWriter{w: &b, seen: map[string]bool{}}
	temp := 31.0
	writeMachines(p, []fleet.ScrapeMachine{{ID: 1, Name: "nas", Status: "up", Reporting: true,
		Smart: []fleet.SmartSummary{{ID: "Example_HDD_8TB-S2", Device: "/dev/sda", Model: "Example HDD 8TB", Health: "ok", TempC: &temp, Status: uptime.StatusUp}}}})
	if want := `farranest_disk_temperature_celsius{machine_id="1",machine="nas",disk="/dev/sda",disk_id="Example_HDD_8TB-S2",model="Example HDD 8TB"} 31`; !strings.Contains(b.String(), want) {
		t.Errorf("missing %s in\n%s", want, b.String())
	}
}
