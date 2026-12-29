package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

// fakeDNSDocker answers like atlas's AdGuard: blocker2 publishes DNS on 53
// before its web on 80, all on the LAN address; dns-only and dns-edited
// publish nothing but DNS.
func fakeDNSDocker(t *testing.T) *dockerapi.Client {
	t.Helper()
	ctr := func(name string, ports ...int) map[string]any {
		var ps []map[string]any
		for _, p := range ports {
			ps = append(ps, map[string]any{"IP": "192.168.1.10", "PrivatePort": p, "PublicPort": p, "Type": "tcp"})
		}
		ps = append(ps, map[string]any{"IP": "192.168.1.10", "PrivatePort": 53, "PublicPort": 53, "Type": "udp"})
		return map[string]any{"Id": strings.Repeat(name[len(name)-1:], 16), "Names": []string{"/" + name}, "Image": "adguard/adguardhome",
			"Labels": map[string]string{"com.docker.compose.project": "network", "com.docker.compose.service": name}, "Ports": ps}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{ctr("blocker2", 53, 80), ctr("dns-only", 53), ctr("dns-edited", 53)})
	}))
	t.Cleanup(srv.Close)
	return dockerapi.New("tcp://" + srv.Listener.Addr().String())
}

func dnsServer(t *testing.T) *client {
	t.Helper()
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		s.Discovery.Docker = fakeDNSDocker(t)
		s.Settings.Update(ctx, func(a *settings.All) error {
			a.Discovery.Docker.Enabled = true
			return nil
		})
	})
	c.setup()
	return c
}

func TestDockerNoHTTPCheckOnDNS(t *testing.T) {
	c := dnsServer(t)
	ctx := context.Background()
	c.srv.Discovery.Scan(ctx)
	c.srv.AutoIncorporate(ctx)

	_, mons := serviceMonitors(c, "Blocker2")
	if mons["http"].Target != "http://192.168.1.10:80" {
		t.Fatalf("the HTTP check goes to the web port, not 53: %+v", mons)
	}
	_, mons = serviceMonitors(c, "Dns Only")
	if _, ok := mons["http"]; ok {
		t.Fatalf("no HTTP check against DNS: %+v", mons["http"])
	}
	if mons["tcp"].Target != "192.168.1.10:53" || len(mons["tcp"].ParentIDs) != 1 || mons["tcp"].ParentIDs[0] != mons["docker"].ID {
		t.Fatalf("a TCP check on the port, under the container monitor: %+v", mons)
	}
}

// An installation from before: Farranest checked http://<LAN>:53. The next scan
// moves the check to the web port, archives it when there is none, and leaves
// alone the one a person edited.
func TestDockerChecksOnNonWebPortCorrected(t *testing.T) {
	c := dnsServer(t)
	ctx := context.Background()
	db := c.srv.Store.DB
	for _, name := range []string{"blocker2", "dns-only", "dns-edited"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container)
			VALUES(?,'http://192.168.1.10:53','','','docker',?,'adguard/adguardhome','[]',1,unixepoch()*1000,'',0,'',?)`, name, "network/"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	c.srv.AutoIncorporate(ctx)
	svc, before := serviceMonitors(c, "blocker2")
	if before["http"].Target != "http://192.168.1.10:53" || svc["url"] != "http://192.168.1.10:53" {
		t.Fatalf("setup: the old version's check: %v %+v", svc, before)
	}
	_, edited := serviceMonitors(c, "dns-edited")
	if resp, out := c.do("PATCH", "/api/v1/monitors/"+strconv.FormatInt(edited["http"].ID, 10), map[string]any{"interval": 120}, true); resp.StatusCode != 200 {
		t.Fatalf("edit by hand: %d %v", resp.StatusCode, out)
	}

	c.srv.Discovery.Scan(ctx)
	c.srv.FixDockerChecks(ctx)
	c.srv.FixDockerChecks(ctx) // twice: nothing more happens

	svc, m := serviceMonitors(c, "blocker2")
	if m["http"].ID != before["http"].ID || m["http"].Target != "http://192.168.1.10:80" || m["http"].ArchivedAt != nil {
		t.Fatalf("moved to the web port: %+v", m["http"])
	}
	if svc["url"] != "http://localhost:80" {
		t.Fatalf("the card follows the web port too: %v", svc["url"])
	}
	svc, m = serviceMonitors(c, "dns-only")
	if m["http"].ArchivedAt == nil || m["http"].Target != "http://192.168.1.10:53" {
		t.Fatalf("no web port: archived, not deleted: %+v", m["http"])
	}
	if svc["monitorId"] != float64(m["docker"].ID) {
		t.Fatalf("the card follows the container monitor: %v %+v", svc, m)
	}
	if _, m := serviceMonitors(c, "dns-edited"); m["http"].Target != "http://192.168.1.10:53" || m["http"].ArchivedAt != nil || m["http"].Interval != 120 {
		t.Fatalf("a check a person edited is never touched: %+v", m["http"])
	}

	_, list := c.doList("GET", "/api/v1/audit?limit=50")
	var fixed, archived int
	for _, e := range list {
		s, _ := e["summary"].(string)
		switch {
		case e["actor"] == "system" && e["action"] == "monitor.update" && strings.Contains(s, "192.168.1.10:80") && strings.Contains(s, "not a web port"):
			fixed++
		case e["actor"] == "system" && e["action"] == "monitor.archive" && strings.Contains(s, "port 53 is not a web port"):
			archived++
		}
	}
	if fixed != 1 || archived != 1 {
		t.Fatalf("audit: %d fixed, %d archived: %v", fixed, archived, list)
	}
}
