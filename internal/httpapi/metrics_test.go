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
	promMeta   = regexp.MustCompile(`^# (HELP|TYPE) ([a-z_:][a-z0-9_:]*) .+$`)
)

func TestPrometheusMetrics(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	cpu := 12.5
	c.srv.Fleet.Ingest(context.Background(), local, agentproto.Metrics{At: time.Now().UnixMilli(), CPU: agentproto.CPU{Pct: &cpu},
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
		`,mount="/"} 100`,
		`state="running"} 1`,
		`state="other"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in\n%s", want, body)
		}
	}
	// Containers are counted by state, never named in a label.
	if strings.Contains(body, `container=`) || strings.Contains(body, `image=`) {
		t.Errorf("a container name became a label:\n%s", body)
	}
}
