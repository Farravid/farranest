package statuspage

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	f.beat(id, "up", time.Now())
	pct := 99.996
	f.views = append(f.views, uptime.View{Config: c, Status: st, LastMessage: c.Name + " refused 192.0.2.77:8989", Uptime30d: &pct})
}

func (f *fixture) beat(id int64, st string, at time.Time) {
	f.t.Helper()
	f.exec(`INSERT INTO heartbeats(monitor_id,t,status) VALUES(?,?,?)`, id, at.UnixMilli(), st)
}

// page is the English page as of now.
func (f *fixture) page(now time.Time) page {
	f.t.Helper()
	p, err := f.build(context.Background(), f.conf, l10n.EN, now)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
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
	for _, x := range []string{"1 service is down", "1 of 2 services are working normally", "99.86\u00a0%", "lasted 1 h"} {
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
	if len(photos.Days) != 30 || strings.Join(got, " ") != "none up down up up" || photos.Days[27].Label != "13 Jun: down for 1 h 30 min" || photos.Summary != "Some downtime on 1 day" {
		t.Fatalf("bar %v, %+v, %q", got, photos.Days[27], photos.Summary)
	}
	if m := p.Groups[1].Items[0]; m.Summary != "No data" || m.Word != "Not being checked" {
		t.Fatalf("a paused monitor without data: %+v", m)
	}
	if p.Overall != "No data for 1 service" || p.Detail != "1 of 2 services are working normally" {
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

// A monitor keeps its last state through inconclusive checks and while
// Farranest is off: without a recent conclusive check the page says nothing.
func TestStaleMonitorsHaveNoData(t *testing.T) {
	now := time.Now()
	old := now.AddDate(0, -3, 0)
	setup := func(st uptime.Status, last time.Time, interval int) *fixture {
		f := newFixture(t)
		f.monitor(1, st, old, uptime.Config{Name: "a", Interval: interval})
		f.exec(`DELETE FROM heartbeats`)
		if !last.IsZero() {
			f.beat(1, string(st), last)
		}
		f.publish(1, "Photos", "", now)
		return f
	}
	f := setup(uptime.StatusUp, now.Add(-6*time.Hour), 60)
	for m := range 360 {
		f.beat(1, "unknown", now.Add(-time.Duration(m)*time.Minute))
	}
	f.views[0].LastCheck = &now
	for name, f := range map[string]*fixture{
		"only inconclusive checks for 6 hours": f,
		"last check 5 days ago":                setup(uptime.StatusUp, now.AddDate(0, 0, -5), 60),
		"no checks kept":                       setup(uptime.StatusDegraded, time.Time{}, 60),
	} {
		p := f.page(now)
		it := p.Groups[0].Items[0]
		if p.State != uptime.StatusUnknown || p.Overall != "There is no data right now" || it.Word != "No data" || it.Days[29].State != "none" {
			t.Errorf("%s: %q, %q, today %q", name, p.Overall, it.Word, it.Days[29].State)
		}
	}
	for name, f := range map[string]*fixture{
		"a minute ago":         setup(uptime.StatusUp, now.Add(-time.Minute), 60),
		"asked every 12 hours": setup(uptime.StatusUp, now.Add(-13*time.Hour), 43200),
	} {
		if p := f.page(now); p.Overall != "Everything is working" {
			t.Errorf("%s: %q", name, p.Overall)
		}
	}
	f = setup(uptime.StatusDown, now.Add(-6*time.Hour), 60)
	f.incident(1, "down", now.Add(-7*time.Hour), nil)
	p := f.page(now)
	if len(p.Open) != 1 || p.Open[0].Word != "No data" || !strings.HasPrefix(p.Open[0].When, "Last known state: down, since ") {
		t.Errorf("open problem of a stale monitor: %+v", p.Open)
	}
}

func TestOverallState(t *testing.T) {
	const up, degraded, down, maint, paused, retired, off = uptime.StatusUp, uptime.StatusDegraded, uptime.StatusDown, uptime.StatusMaintenance, uptime.StatusPaused, uptime.StatusRetired, uptime.StatusOff
	for _, c := range []struct {
		list  []uptime.Status
		state uptime.Status
		text  string
	}{
		{[]uptime.Status{up, up}, up, "Everything is working"},
		{[]uptime.Status{up, degraded, maint}, degraded, "1 service has problems"},
		{[]uptime.Status{degraded, down, maint}, down, "1 service is down"},
		{[]uptime.Status{up, maint, off}, maint, "Maintenance in progress"},
		{[]uptime.Status{up, retired, off}, uptime.StatusUnknown, "2 services are not running"},
		{[]uptime.Status{off}, uptime.StatusUnknown, "1 service is not running"},
		{[]uptime.Status{up, paused}, uptime.StatusUnknown, "No data for 1 service"},
		{[]uptime.Status{paused}, uptime.StatusUnknown, "There is no data right now"},
	} {
		f := newFixture(t)
		now := time.Now()
		for i, st := range c.list {
			f.monitor(int64(i+1), st, now.Add(-time.Hour), uptime.Config{Name: "a"})
			f.publish(int64(i+1), fmt.Sprint("Service ", i), "", now)
		}
		if p := f.page(now); p.State != c.state || p.Overall != c.text {
			t.Errorf("%v: %s %q, want %s %q", c.list, p.State, p.Overall, c.state, c.text)
		}
	}
}

// The figure is summed up every few minutes and skips inconclusive checks.
func TestAvailabilityAgreesWithTheOutage(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond) // as the database keeps it
	for _, c := range []struct {
		status string
		ago    time.Duration
		want   string
	}{
		{"down", time.Second, "99.99\u00a0%"},
		{"down", 72 * time.Hour, "90\u00a0%"},
		{"degraded", time.Hour, "100\u00a0%"},
	} {
		f := newFixture(t)
		f.monitor(1, uptime.Status(c.status), now.AddDate(0, -3, 0), uptime.Config{Name: "a"})
		full := 100.0
		f.views[0].Uptime30d = &full
		f.publish(1, "Photos", "", now)
		f.incident(1, c.status, now.Add(-c.ago), nil)
		if got := f.page(now).Groups[0].Items[0].Uptime; got != c.want {
			t.Errorf("%s for %s: %q, want %q", c.status, c.ago, got, c.want)
		}
	}
}

func TestDaysAndHoursAreLocal(t *testing.T) {
	now := time.Date(2026, 6, 15, 20, 0, 0, 0, time.UTC) // 16 June, 08:00 in Auckland
	f := newFixture(t)
	f.conf.General.Timezone = "Pacific/Auckland"
	f.monitor(1, uptime.StatusUp, now.AddDate(0, -3, 0), uptime.Config{Name: "a"})
	f.publish(1, "Photos", "", now)
	f.incident(1, "down", now.Add(-7*time.Hour), now.Add(-6*time.Hour)) // 01:00 to 02:00
	p := f.page(now)
	if !strings.HasPrefix(p.Updated, "Updated 16 Jun, 08:00 ") || p.Recent[0].When != "16 Jun, 01:00, lasted 1 h" {
		t.Errorf("%q, %q", p.Updated, p.Recent[0].When)
	}
	if d := p.Groups[0].Items[0].Days; d[29].Label != "16 Jun: down for 1 h" || d[28].State == "down" {
		t.Errorf("days: %+v", d[28:])
	}

	// The setting left alone: the server's own zone, not UTC.
	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	prev := time.Local
	time.Local = loc
	defer func() { time.Local = prev }()
	for _, tz := range []string{"Etc/UTC", "", "Not/AZone"} {
		f.conf.General.Timezone = tz
		if p := f.page(now); p.Updated != "Updated 16 Jun, 05:00 JST" {
			t.Errorf("time zone %q: %q", tz, p.Updated)
		}
	}
}

func TestDownWinsTheDay(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.monitor(1, uptime.StatusUp, now.AddDate(0, -3, 0), uptime.Config{Name: "a"})
	f.publish(1, "Photos", "", now)
	f.incident(1, "down", now.Add(-time.Hour), now.Add(-54*time.Minute))
	f.exec(`INSERT INTO incidents(monitor_id,status,started_at,ended_at,cause,message) VALUES(1,'degraded',?,?,'','')`, now.Add(-9*time.Hour).UnixMilli(), now.Add(-2*time.Hour).UnixMilli())
	if it := f.page(now).Groups[0].Items[0]; it.Days[29].Label != "15 Jun: down for 6 min" || it.Summary != "Some downtime on 1 day" {
		t.Fatalf("%+v, %q", it.Days[29], it.Summary)
	}
}

func TestPlannedMaintenance(t *testing.T) {
	now := time.Now()
	f := newFixture(t)
	f.monitor(1, uptime.StatusUp, now.AddDate(0, -3, 0), uptime.Config{Name: "a"})
	f.monitor(2, uptime.StatusUp, now.AddDate(0, -3, 0), uptime.Config{Name: "hidden"})
	f.publish(1, "Photos", "", now)
	from := now.AddDate(0, 0, 13)
	f.window("one", "[1]", "", from, from.Add(time.Hour))
	f.window("reads the same", "[1,2]", "", from, from.Add(time.Hour))
	f.window("too far", "[1]", "", now.AddDate(0, 0, 15), now.AddDate(0, 0, 16))
	if m := f.page(now).Maintenance; len(m) != 1 || m[0].Names != "Photos" || m[0].Active {
		t.Fatalf("maintenance: %+v", m)
	}
}

func TestLanguageAddsNoCacheKeys(t *testing.T) {
	f := newFixture(t)
	for _, l := range []string{"en", "es", "fr", "ES", "en-GB", "../x", strings.Repeat("y", 500)} {
		f.get("/?lang=" + url.QueryEscape(l))
		f.get("/", "Accept-Language", l)
	}
	if len(f.cache) != 2 {
		t.Fatalf("%d cached pages, want one for each language", len(f.cache))
	}
}

func TestPageIsNotStoredNorServedWhileOff(t *testing.T) {
	f := newFixture(t)
	f.monitor(1, uptime.StatusUp, time.Now().Add(-time.Hour), uptime.Config{Name: "a"})
	f.publish(1, "Photos", "", time.Now())
	if w := f.get("/"); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("on: %d %v", w.Code, w.Header())
	}
	f.conf.StatusPage.Enabled = false
	clear(f.cache)
	if w := f.get("/"); w.Code != 503 || strings.Contains(w.Body.String(), "Photos") {
		t.Fatalf("off: %d %s", w.Code, w.Body)
	}
}

// raw sends one request as written and returns what comes back within wait.
func raw(t *testing.T, addr, req string, wait time.Duration) (net.Conn, string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	io.WriteString(c, req)
	c.SetReadDeadline(time.Now().Add(wait))
	b := make([]byte, 4096)
	n, _ := c.Read(b)
	return c, string(b[:n])
}

func TestServerLimits(t *testing.T) {
	f := newFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.Addr = ln.Addr().String()
	ln.Close()
	f.Apply()

	if _, got := raw(t, f.Addr, "OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n", 5*time.Second); !strings.HasPrefix(got, "HTTP/1.1 405") || !strings.Contains(got, "Content-Security-Policy") {
		t.Errorf("OPTIONS *: %q", got)
	}
	if _, got := raw(t, f.Addr, "GET / HTTP/1.1\r\nHost: x\r\nX-Long: "+strings.Repeat("x", 20<<10)+"\r\n\r\n", 5*time.Second); !strings.HasPrefix(got, "HTTP/1.1 431") {
		t.Errorf("20 KB of headers: %.60q", got)
	}
	hs := f.httpServer()
	for name, d := range map[string]time.Duration{"header": hs.ReadHeaderTimeout, "read": hs.ReadTimeout, "write": hs.WriteTimeout, "idle": hs.IdleTimeout} {
		if d <= 0 || d > 15*time.Second {
			t.Errorf("%s timeout: %s", name, d)
		}
	}

	f.conf.StatusPage.Enabled = false
	f.Apply() // frees the places taken above
	f.conf.StatusPage.Enabled = true
	f.Apply()
	const req = "GET /icon.svg HTTP/1.1\r\nHost: x\r\n\r\n"
	var conns []net.Conn
	for range maxConns {
		c, got := raw(t, f.Addr, req, 5*time.Second)
		if !strings.HasPrefix(got, "HTTP/1.1 200") {
			t.Fatalf("connection %d: %q", len(conns)+1, got)
		}
		conns = append(conns, c)
	}
	last, got := raw(t, f.Addr, req, 300*time.Millisecond)
	if got != "" {
		t.Fatalf("connection %d was served", maxConns+1)
	}
	conns[0].Close()
	last.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := last.Read(make([]byte, 100)); n == 0 {
		t.Fatalf("a place was freed and the next one was not served: %v", err)
	}
}
