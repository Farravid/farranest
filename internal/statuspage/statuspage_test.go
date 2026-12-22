package statuspage

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

type fixture struct {
	*Server
	t     *testing.T
	st    *store.Store
	conf  settings.All
	views []uptime.View
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &fixture{t: t, st: st}
	f.conf.General.Timezone = "UTC"
	f.conf.StatusPage.Enabled = true
	f.Server, err = New(&Server{Addr: "127.0.0.1:0", DB: st.DB, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Views: func() []uptime.View { return f.views }, Settings: func() settings.All { return f.conf }}, os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.st.DB.Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) monitor(id int64, st uptime.Status, created time.Time, c uptime.Config) {
	f.t.Helper()
	c.ID = id
	b, _ := json.Marshal(c)
	f.exec(`INSERT INTO monitors(id,config,created_at) VALUES(?,?,?)`, id, string(b), created.UnixMilli())
	pct := 99.996
	f.views = append(f.views, uptime.View{Config: c, Status: st, LastMessage: c.Name + " refused 192.0.2.77:8989", Uptime30d: &pct})
}

func (f *fixture) publish(id int64, name, group string, since time.Time) {
	f.conf.StatusPage.Items = append(f.conf.StatusPage.Items, settings.StatusItem{MonitorID: id, Name: name, Group: group, Since: since})
}

func (f *fixture) get(path string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	f.Handler().ServeHTTP(w, r)
	return w
}

func (f *fixture) window(name, ids, reason string, from, to time.Time) {
	f.exec(`INSERT INTO maintenance(name,monitor_ids,starts_at,ends_at,reason,created_by,created_at) VALUES(?,?,?,?,?,'person:casey',0)`,
		name, ids, from.UnixMilli(), to.UnixMilli(), reason)
}

func (f *fixture) incident(id int64, status string, from time.Time, to any) {
	if x, ok := to.(time.Time); ok {
		to = x.UnixMilli()
	}
	f.exec(`INSERT INTO incidents(id,monitor_id,status,started_at,ended_at,cause,message) VALUES(?,?,?,?,?,'timeout','dial tcp 192.0.2.77:8989: connection refused by nas.home.arpa')`,
		id+70000, id, status, from.UnixMilli(), to)
}

// The whole answer, headers included, says nothing about what was not chosen
// nor how the chosen monitors are set up.
func TestPageLeaksNothingInternal(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	old := now.AddDate(0, -3, 0)
	f.monitor(41007, uptime.StatusDown, old, uptime.Config{Name: "sonarr-internal", Type: "http", Target: "https://nas.home.arpa:8989/ping?apikey=k3y-value"})
	f.monitor(41008, uptime.StatusUp, old, uptime.Config{Name: "immich_server", Type: "tcp", Target: "192.0.2.77:2283"})
	f.monitor(41009, uptime.StatusDown, old, uptime.Config{Name: "hidden-vault", Type: "http", Target: "https://vault.example.com:8443/"})
	f.monitor(41010, uptime.StatusDegraded, old, uptime.Config{Name: "hidden-mail", Type: "tcp", Target: "mail.example.com:993"})
	for _, id := range []int64{41007, 41008, 41009, 41010} {
		f.incident(id, "down", now.Add(-26*time.Hour), now.Add(-25*time.Hour))
	}
	f.window("Swap the disk of nas.home.arpa", "[41008,41009]", "hidden-vault too", now.Add(-time.Hour), now.Add(time.Hour))
	f.window("Only the hidden vault", "[41009]", "", now.Add(time.Hour), now.Add(2*time.Hour))
	f.publish(41007, "Shows <b>& series", "At home", now)
	f.publish(41008, "Photos", "At home", now)

	internal := []string{"sonarr", "immich", "hidden", "secret", "nas", "home.arpa", "example.com", "192.0.2", "apikey", "k3y-value", "refused", "timeout", "dial",
		"vault", "mail", "disk", "casey", "8989", "2283", "8443", "993", "41007", "41008", "41009", "41010", "7100", "http:", "tcp", "monitor"}
	for _, lang := range []string{l10n.EN, l10n.ES} {
		w := f.get("/?lang=" + lang)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", lang, w.Code, w.Body)
		}
		var all strings.Builder
		w.Header().Write(&all)
		all.WriteString(w.Body.String())
		body := strings.ReplaceAll(strings.ToLower(all.String()), "aria-hidden", "")
		for _, x := range internal {
			if strings.Contains(body, x) {
				t.Errorf("%s: the answer contains %q\n%s", lang, x, body)
			}
		}
		for _, x := range []string{"Shows &lt;b&gt;&amp; series", "Photos", "At home"} {
			if !strings.Contains(w.Body.String(), x) {
				t.Errorf("%s: the page lacks %q", lang, x)
			}
		}
	}
	// Counts are of the chosen two, out of four monitors and three down.
	body := f.get("/?lang=en").Body.String()
	for _, x := range []string{"1 service is down", "1 of 2 services are working normally", "99.99\u00a0%", "lasted 1 h"} {
		if !strings.Contains(body, x) {
			t.Errorf("the page lacks %q\n%s", x, body)
		}
	}
	if n := strings.Count(body, "In progress") + strings.Count(body, "Planned"); n != 1 {
		t.Errorf("%d maintenances, want only the one of a chosen monitor", n)
	}
}

func TestHeadersAndMethods(t *testing.T) {
	f := newFixture(t)
	f.monitor(1, uptime.StatusUp, time.Now().Add(-time.Hour), uptime.Config{Name: "a"})
	f.publish(1, "Photos", "", time.Now())
	for _, path := range []string{"/", "/style.css", "/font.woff2", "/font-ext.woff2", "/icon.svg", "/nope"} {
		h := f.get(path, "Cookie", "farranest_session=x").Header()
		csp := h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "script-src") ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" || h.Get("Set-Cookie") != "" {
			t.Errorf("%s: headers %v", path, h)
		}
	}
	if strings.Contains(f.get("/").Header().Get("Content-Security-Policy"), "unsafe") {
		t.Error("the page's policy allows inline code")
	}
	if body := f.get("/").Body.String(); strings.Contains(body, "<script") || strings.Contains(body, "style=") || strings.Contains(body, "<form") {
		t.Error("the page has a script, a form or an inline style")
	}
	for _, path := range []string{"/api/v1/monitors", "/api/v1/status-page", "/healthz", "/metrics", "/mcp", "/index.html", "/..%2fetc"} {
		if w := f.get(path); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		w := httptest.NewRecorder()
		f.Handler().ServeHTTP(w, httptest.NewRequest(m, "/", nil))
		if w.Code != 405 {
			t.Errorf("%s: %d", m, w.Code)
		}
	}
	w := httptest.NewRecorder()
	f.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/", strings.NewReader("x")))
	if w.Code != 413 {
		t.Errorf("a body: %d", w.Code)
	}
}

func TestLanguage(t *testing.T) {
	f := newFixture(t)
	f.monitor(1, uptime.StatusUp, time.Now().Add(-time.Hour), uptime.Config{Name: "a"})
	f.publish(1, "Down", "", time.Now()) // a public name is never translated
	es := f.get("/", "Accept-Language", "es-ES,es;q=0.9").Body.String()
	if !strings.Contains(es, `<html lang="es">`) || !strings.Contains(es, "Todo funciona") || !strings.Contains(es, "<strong>Down</strong>") {
		t.Errorf("Spanish page:\n%s", es)
	}
	if en := f.get("/", "Accept-Language", "fr"); !strings.Contains(en.Body.String(), "Everything is working") {
		t.Error("English is the default")
	}
	// Every text of the page is in the Spanish list.
	src := pageHTML
	for _, file := range []string{"page.go", "server.go"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		src += string(b)
	}
	keys := regexp.MustCompile(`(?:\.T\(?|\btext\(lang,|plural\(\*?p, [^"]*?,|plural\(\*?p, [^"]*"[^"]*",)\s*"([^"]+)"`).FindAllStringSubmatch(src, -1)
	if len(keys) < 25 {
		t.Fatalf("only %d texts found", len(keys))
	}
	for _, k := range keys {
		if l10n.StatusPage[k[1]] == "" {
			t.Errorf("no Spanish for %q", k[1])
		}
	}
	for st, w := range words {
		if l10n.StatusPage[w] == "" {
			t.Errorf("no Spanish for %s", st)
		}
	}
	verbs := regexp.MustCompile(`%[a-z]`)
	for en, es := range l10n.StatusPage {
		if strings.Join(verbs.FindAllString(en, -1), "") != strings.Join(verbs.FindAllString(es, -1), "") {
			t.Errorf("%q and %q take different values", en, es)
		}
	}
}

// SQLite gives a deleted monitor's id to the next one: it was never published.
func TestReusedIdAndArchivedStayHidden(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	f.monitor(1, uptime.StatusUp, now, uptime.Config{Name: "new"})
	f.monitor(2, uptime.StatusUp, now.Add(-2*time.Hour), uptime.Config{Name: "archived", ArchivedAt: &now})
	f.publish(1, "Old one", "", now.Add(-time.Hour))
	f.publish(2, "Archived one", "", now)
	f.publish(3, "Deleted one", "", now)
	body := f.get("/").Body.String()
	if strings.Contains(body, " one") || !strings.Contains(body, "There is nothing to show yet") {
		t.Fatalf("page:\n%s", body)
	}
}

func TestBarAndOverall(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, -3, 0)
	f.monitor(1, uptime.StatusUp, old, uptime.Config{Name: "a"})
	f.monitor(2, uptime.StatusPaused, old, uptime.Config{Name: "b"})
	f.publish(1, "Photos", "", now)
	f.publish(2, "Music", "Rest", now)
	for _, d := range []int{1, 2, 3} {
		f.exec(`INSERT INTO rollups(monitor_id,res,t,n,up_n,degraded_n,down_n,other_n) VALUES(1,3600,?,60,60,0,0,0)`, now.AddDate(0, 0, -d).UnixMilli())
	}
	f.incident(1, "down", now.AddDate(0, 0, -2), now.AddDate(0, 0, -2).Add(90*time.Minute))
	p, err := f.build(context.Background(), f.conf, l10n.EN, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Groups) != 2 || p.Groups[0].Name != "Other services" || p.Groups[1].Name != "Rest" {
		t.Fatalf("groups: %+v", p.Groups)
	}
	photos := p.Groups[0].Items[0]
	var got []string
	for _, d := range photos.Days[25:] {
		got = append(got, d.State)
	}
	if len(photos.Days) != 30 || strings.Join(got, " ") != "none up down up up" || photos.Days[27].Label != "13 Jun: down for 1 h 30 min" || photos.Summary != "Down on 1 day" {
		t.Fatalf("bar %v, %+v, %q", got, photos.Days[27], photos.Summary)
	}
	if m := p.Groups[1].Items[0]; m.Summary != "No data" || m.Word != "Not being checked" {
		t.Fatalf("a paused monitor without data: %+v", m)
	}
	if p.Overall != "No known problems" || p.Detail != "1 of 2 services are working normally" {
		t.Fatalf("overall %q, %q", p.Overall, p.Detail)
	}
}

func TestCacheAndErrors(t *testing.T) {
	f := newFixture(t)
	f.monitor(1, uptime.StatusUp, time.Now().Add(-time.Hour), uptime.Config{Name: "a"})
	f.publish(1, "Photos", "", time.Now())
	reads := 0
	views := f.Views
	f.Views = func() []uptime.View { reads++; return views() }
	for range 50 {
		f.get("/?lang=en&x=" + time.Now().String()[:4])
	}
	if reads != 1 {
		t.Fatalf("%d readings for 50 visits", reads)
	}
	// A saved change empties the cache: what was just hidden is gone.
	f.conf.StatusPage.Items = nil
	f.Apply()
	if strings.Contains(f.get("/?lang=en").Body.String(), "Photos") {
		t.Fatal("a hidden service still shows")
	}
	f.Apply()
	f.st.Close()
	w := f.get("/?lang=en")
	if w.Code != 503 || strings.Contains(w.Body.String(), "sql") || w.Header().Get("Retry-After") == "" {
		t.Fatalf("with the database closed: %d %q", w.Code, w.Body)
	}
}

func TestPortFollowsTheSetting(t *testing.T) {
	f := newFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.Addr = ln.Addr().String()
	f.conf.StatusPage.Enabled = false
	f.Apply()
	if on, err := f.Listening(); on || err != nil {
		t.Fatalf("off: %v %v", on, err)
	}
	f.conf.StatusPage.Enabled = true
	f.Apply()
	if on, err := f.Listening(); on || err == nil {
		t.Fatalf("port taken: %v %v", on, err)
	}
	ln.Close()
	f.Apply()
	resp, err := http.Get("http://" + f.Addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("on: %d", resp.StatusCode)
	}
	f.conf.StatusPage.Enabled = false
	f.Apply()
	if c, err := net.Dial("tcp", f.Addr); err == nil {
		c.Close()
		t.Fatal("the port is still open")
	}
}

func TestDarkPaletteFollowsTheBrowser(t *testing.T) {
	css := newFixture(t).get("/style.css").Body.String()
	if !strings.Contains(css, "@media (prefers-color-scheme: dark) {\n:root {") || strings.Contains(css, "data-theme='dark'") {
		t.Fatal("no dark palette for the browser's theme")
	}
	if strings.Count(css, "{") != strings.Count(css, "}") {
		t.Fatal("unbalanced braces")
	}
}
