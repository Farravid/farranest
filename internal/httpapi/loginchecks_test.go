package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/uptime"
)

// Checks created before on the public address of a route behind
// forward_auth (allowLoginPage) only ever see the login page. They stay, with
// their name and history, but the card follows the container's monitor; one
// a person edited is left alone.
func TestLoginWallChecksHandTheCardToTheContainer(t *testing.T) {
	c := newServer(t)
	c.setup()
	ctx := context.Background()
	eng := c.srv.Engine
	card := func(name string, edited bool) (svc, ctr, web int64) {
		res, err := c.srv.Store.DB.Exec(`INSERT INTO services(name,url,source,source_ref,created_at) VALUES(?,?,?,?,?)`, name, "https://"+name+".home.arpa", "caddyfile", name+".home.arpa", time.Now().UnixMilli())
		if err != nil {
			t.Fatal(err)
		}
		svc, _ = res.LastInsertId()
		d, _ := eng.Create(ctx, uptime.Config{Name: name + " (contenedor)", Type: "docker", Target: name, ServiceID: &svc})
		h, _ := eng.Create(ctx, uptime.Config{Name: name, Type: "http", Target: "https://" + name + ".home.arpa", AllowLoginPage: true, ExpectedStatus: "200-499", ParentIDs: []int64{d.ID}, ServiceID: &svc})
		c.srv.Store.DB.Exec(`UPDATE services SET monitor_id=? WHERE id=?`, h.ID, svc)
		if edited {
			c.srv.Audit.Record(ctx, "admin", "monitor.update", "monitor:"+id64(h.ID), "editada", nil)
		}
		return svc, d.ID, h.ID
	}
	sonarr, sonarrCtr, sonarrWeb := card("sonarr", false)
	radarr, _, radarrWeb := card("radarr", true)

	c.srv.FixLoginChecks(ctx)
	c.srv.FixLoginChecks(ctx) // a second pass changes nothing more
	main := func(svc int64) (id int64) {
		c.srv.Store.DB.QueryRow(`SELECT monitor_id FROM services WHERE id=?`, svc).Scan(&id)
		return id
	}
	if main(sonarr) != sonarrCtr {
		t.Fatalf("sonarr's card must follow its container: %d", main(sonarr))
	}
	if v, ok := eng.View(sonarrWeb); !ok || v.ArchivedAt != nil || v.Name != "sonarr" {
		t.Fatalf("the check stays, same name, not archived: %+v", v)
	}
	if main(radarr) != radarrWeb {
		t.Fatal("a check a person edited is left alone")
	}
	var n int
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM audit WHERE target=? AND action='service.update'`, "service:"+id64(sonarr)).Scan(&n)
	if n != 1 {
		t.Fatalf("one audit entry, got %d", n)
	}
}

// A card whose monitor a person chose keeps it; and a database error during
// the pass must not take Farranest down (it runs after every scan).
func TestLoginWallChecksRespectThePersonAndSurviveErrors(t *testing.T) {
	c := newServer(t)
	c.setup()
	ctx := context.Background()
	eng := c.srv.Engine
	res, _ := c.srv.Store.DB.Exec(`INSERT INTO services(name,url,source,source_ref,created_at) VALUES('bazarr','https://bazarr.home.arpa','caddyfile','bazarr.home.arpa',?)`, time.Now().UnixMilli())
	svc, _ := res.LastInsertId()
	d, _ := eng.Create(ctx, uptime.Config{Name: "bazarr (contenedor)", Type: "docker", Target: "bazarr", ServiceID: &svc})
	h, _ := eng.Create(ctx, uptime.Config{Name: "bazarr", Type: "http", Target: "https://bazarr.home.arpa", AllowLoginPage: true, ExpectedStatus: "200-499", ParentIDs: []int64{d.ID}, ServiceID: &svc})
	c.srv.Store.DB.Exec(`UPDATE services SET monitor_id=? WHERE id=?`, h.ID, svc)
	c.srv.Audit.Record(ctx, "admin", "service.update", "service:"+id64(svc), "Servicio «bazarr» editado", nil)
	c.srv.FixLoginChecks(ctx)
	var main int64
	c.srv.Store.DB.QueryRow(`SELECT monitor_id FROM services WHERE id=?`, svc).Scan(&main)
	if main != h.ID {
		t.Fatalf("a card a person edited keeps its monitor: %d", main)
	}

	c.srv.Store.DB.Exec(`DELETE FROM audit`)
	c.srv.Store.DB.Exec(`UPDATE services SET monitor_id=? WHERE id=?`, h.ID, svc)
	c.srv.Store.DB.Exec(`CREATE TRIGGER no_cards BEFORE UPDATE ON services BEGIN SELECT RAISE(ABORT, 'disco lleno'); END`)
	c.srv.FixLoginChecks(ctx) // must not panic
}
