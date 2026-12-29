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
	"github.com/farravid/farranest/internal/uptime"
)

// fakeDocker answers /containers/json like atlas: Immich published only on
// the host's 127.0.0.1, Jellyfin and Sonarr on every interface.
func fakeDocker(t *testing.T) *dockerapi.Client {
	t.Helper()
	ctr := func(project, service, name string, port int, ips ...string) map[string]any {
		var ports []map[string]any
		for _, ip := range ips {
			ports = append(ports, map[string]any{"IP": ip, "PrivatePort": port, "PublicPort": port, "Type": "tcp"})
		}
		return map[string]any{"Id": strings.Repeat(service[:1], 16), "Names": []string{"/" + name}, "Image": service,
			"Labels": map[string]string{"com.docker.compose.project": project, "com.docker.compose.service": service}, "Ports": ports}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{
			ctr("photos", "immich", "immich_server", 2283, "127.0.0.1"),
			ctr("media", "jellyfin", "jellyfin", 8096, "0.0.0.0", "::"),
			ctr("media", "sonarr", "sonarr", 8989, "0.0.0.0"),
			ctr("media", "radarr", "radarr", 7878, "::1"),
		})
	}))
	t.Cleanup(srv.Close)
	return dockerapi.New("tcp://" + srv.Listener.Addr().String())
}

func dockerServer(t *testing.T) *client {
	t.Helper()
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		s.Discovery.Docker = fakeDocker(t)
		s.Settings.Update(ctx, func(a *settings.All) error {
			a.Discovery.Docker.Enabled = true
			return nil
		})
	})
	c.setup()
	return c
}

// serviceMonitors returns a service's monitors by type (archived included).
func serviceMonitors(c *client, name string) (svc map[string]any, mons map[string]uptime.View) {
	_, svcs := c.doList("GET", "/api/v1/services")
	for _, s := range svcs {
		if s["name"] == name {
			svc = s
		}
	}
	if svc == nil {
		c.t.Fatalf("no service %q: %v", name, svcs)
	}
	mons = map[string]uptime.View{}
	for _, v := range c.srv.Engine.Views() {
		if v.ServiceID != nil && *v.ServiceID == int64(svc["id"].(float64)) {
			mons[v.Type] = v
		}
	}
	return svc, mons
}

func TestDockerChecksFromFarranestsContainer(t *testing.T) {
	c := dockerServer(t)
	ctx := context.Background()
	c.srv.Discovery.Scan(ctx)

	_, pending := c.doList("GET", "/api/v1/discovered")
	for _, d := range pending {
		if d["name"] == "Immich" && !strings.Contains(d["noCheck"].(string), "127.0.0.1") {
			t.Fatalf("the tray must say why Immich has no HTTP check: %v", d)
		}
	}
	c.srv.AutoIncorporate(ctx)

	svc, mons := serviceMonitors(c, "Immich")
	if _, ok := mons["http"]; ok {
		t.Fatalf("a port only on the host's 127.0.0.1 can't be checked from Farranest's container: %+v", mons["http"])
	}
	if mons["docker"].ID == 0 || svc["monitorId"] != float64(mons["docker"].ID) {
		t.Fatalf("the container monitor must watch Immich: %v %+v", svc, mons)
	}
	if svc["url"] != "http://localhost:2283" {
		t.Fatalf("the card link stays as it was: %v", svc["url"])
	}
	if _, mons := serviceMonitors(c, "Radarr"); mons["http"].ID != 0 {
		t.Fatalf("::1 is loopback too: %+v", mons["http"])
	}

	_, mons = serviceMonitors(c, "Jellyfin")
	if mons["http"].Target != "http://host.docker.internal:8096" || len(mons["http"].ParentIDs) != 1 || mons["http"].ParentIDs[0] != mons["docker"].ID {
		t.Fatalf("a port on every interface is checked through host.docker.internal: %+v", mons)
	}

	items, _ := c.srv.Review.List(ctx, false)
	found := false
	for _, it := range items {
		if strings.Contains(it.Summary, "No HTTP check") && strings.Contains(it.Summary, "Immich") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the review item must say which services have no HTTP check: %v", items)
	}
}

// An installation from before: HTTP checks against localhost:<port>, which is
// Farranest's own container. The next scan fixes them, except the one a person edited.
func TestDockerChecksOnLocalhostCorrected(t *testing.T) {
	c := dockerServer(t)
	ctx := context.Background()
	db := c.srv.Store.DB
	for _, d := range []struct{ name, ref, ctr string }{
		{"Immich", "photos/immich", "immich_server:2283"},
		{"Jellyfin", "media/jellyfin", "jellyfin:8096"},
		{"Sonarr", "media/sonarr", "sonarr:8989"},
	} {
		ctr, port, _ := strings.Cut(d.ctr, ":")
		if _, err := db.ExecContext(ctx, `INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container)
			VALUES(?,?,'','','docker',?,'','[]',1,unixepoch()*1000,'',0,'',?)`, d.name, "http://localhost:"+port, d.ref, ctr); err != nil {
			t.Fatal(err)
		}
	}
	c.srv.AutoIncorporate(ctx)
	_, before := serviceMonitors(c, "Immich")
	if before["http"].Target != "http://localhost:2283" {
		t.Fatalf("setup: the old version's check: %+v", before)
	}
	_, sonarr := serviceMonitors(c, "Sonarr")
	if resp, out := c.do("PATCH", "/api/v1/monitors/"+strconv.FormatInt(sonarr["http"].ID, 10), map[string]any{"interval": 120}, true); resp.StatusCode != 200 {
		t.Fatalf("edit by hand: %d %v", resp.StatusCode, out)
	}

	// Startup: nothing known yet about how the ports are published.
	c.srv.FixDockerChecks(ctx)
	if _, m := serviceMonitors(c, "Jellyfin"); m["http"].Target != "http://localhost:8096" {
		t.Fatalf("without a scan there is nothing to go on: %+v", m["http"])
	}

	c.srv.Discovery.Scan(ctx)
	c.srv.FixDockerChecks(ctx)
	c.srv.FixDockerChecks(ctx) // twice: nothing more happens

	_, m := serviceMonitors(c, "Jellyfin")
	if m["http"].Target != "http://host.docker.internal:8096" || m["http"].ArchivedAt != nil {
		t.Fatalf("reachable port: %+v", m["http"])
	}
	svc, m := serviceMonitors(c, "Immich")
	if m["http"].ArchivedAt == nil || m["http"].Target != "http://localhost:2283" {
		t.Fatalf("a port only on loopback: archived, not deleted: %+v", m["http"])
	}
	if svc["monitorId"] != float64(m["docker"].ID) {
		t.Fatalf("the card follows the container monitor: %v %+v", svc, m)
	}
	if _, m := serviceMonitors(c, "Sonarr"); m["http"].Target != "http://localhost:8989" || m["http"].ArchivedAt != nil || m["http"].Interval != 120 {
		t.Fatalf("a check a person edited is never touched: %+v", m["http"])
	}

	_, list := c.doList("GET", "/api/v1/audit?limit=50")
	var fixed, archived int
	for _, e := range list {
		s, _ := e["summary"].(string)
		switch {
		case e["actor"] == "system" && e["action"] == "monitor.update" && strings.Contains(s, "host.docker.internal:8096"):
			fixed++
		case e["actor"] == "system" && e["action"] == "monitor.archive" && strings.Contains(s, "127.0.0.1"):
			archived++
		}
	}
	if fixed != 1 || archived != 1 {
		t.Fatalf("audit: %d fixed, %d archived: %v", fixed, archived, list)
	}
}

// The label farranest.check now asks for a TCP check: the old HTTP one on
// localhost is archived with a reason, and the container's monitor stays.
func TestDockerCheckOnLocalhostWithATCPLabel(t *testing.T) {
	c := dockerServer(t)
	ctx := context.Background()
	if _, err := c.srv.Store.DB.ExecContext(ctx, `INSERT INTO discovered(name,url,grp,icon,source,source_ref,image,ports,first_seen,last_seen,check_url,protected,unit,container)
		VALUES('Cache','http://localhost:6380','','','docker','data/cache','','[]',1,unixepoch()*1000,'',0,'','cache')`); err != nil {
		t.Fatal(err)
	}
	c.srv.AutoIncorporate(ctx)
	if _, m := serviceMonitors(c, "Cache"); m["http"].Target != "http://localhost:6380" {
		t.Fatalf("setup: %+v", m)
	}
	c.srv.Store.DB.ExecContext(ctx, `UPDATE discovered SET check_url='tcp://192.0.2.10:6380' WHERE source_ref='data/cache'`)
	c.srv.FixDockerChecks(ctx)
	if _, m := serviceMonitors(c, "Cache"); m["http"].ArchivedAt == nil || m["docker"].ArchivedAt != nil {
		t.Fatalf("monitors: %+v", m)
	}
	_, list := c.doList("GET", "/api/v1/audit?limit=50")
	for _, e := range list {
		if s, _ := e["summary"].(string); e["action"] == "monitor.archive" && strings.Contains(s, "its label does not ask for an HTTP check") {
			return
		}
	}
	t.Fatalf("no reason in the audit log: %v", list)
}
