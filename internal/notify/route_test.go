package notify

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

func testSettings(t *testing.T, edit func(a *settings.All)) *settings.Service {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var key [32]byte
	box, _ := secrets.New(secrets.Keys{Seal: key})
	set, err := settings.Load(context.Background(), st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Update(context.Background(), func(a *settings.All) error { edit(a); return nil }); err != nil {
		t.Fatal(err)
	}
	return set
}

type ntfyMsg struct{ Title, Message string }

func ntfyServer(t *testing.T) (*httptest.Server, chan ntfyMsg) {
	got := make(chan ntfyMsg, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m ntfyMsg
		json.NewDecoder(r.Body).Decode(&m)
		got <- m
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func collect[T any](ch chan T, wait time.Duration) []T {
	var out []T
	deadline := time.After(wait)
	for {
		select {
		case m := <-ch:
			out = append(out, m)
		case <-deadline:
			return out
		}
	}
}

// A channel set to critical gets outages and their recoveries, not warnings;
// the webhook, left at info, gets all of them.
func TestMinSeverityPerChannel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ntfy, got := ntfyServer(t)
	hooks := make(chan string, 16)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hooks <- string(b)
	}))
	defer hook.Close()
	set := testSettings(t, func(a *settings.All) {
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: ntfy.URL, Topic: "t", Route: settings.Route{MinSeverity: "critical"}}
		a.Notifications.Webhook = settings.Webhook{Enabled: true, URL: hook.URL}
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go d.Run(ctx)
	d.Send(Notification{Kind: "degraded", Title: "Degraded: web", Severity: SeverityWarning})
	d.Send(Notification{Kind: "down", Title: "Down: db", Severity: SeverityCritical})
	d.Send(Notification{Kind: "recovered", Title: "Recovered: db", Severity: SeverityInfo, RouteSeverity: SeverityCritical})
	d.Send(Notification{Kind: "recovered", Title: "Recovered: web", Severity: SeverityInfo, RouteSeverity: SeverityWarning})
	msgs := collect(got, 1500*time.Millisecond)
	var titles []string
	for _, m := range msgs {
		titles = append(titles, m.Title)
	}
	if strings.Join(titles, "|") != "Down: db|Recovered: db" {
		t.Errorf("ntfy got %q, want the outage and its recovery only", titles)
	}
	if n := len(collect(hooks, 200*time.Millisecond)); n != 4 {
		t.Errorf("webhook got %d notices, want 4", n)
	}
}

func TestPasses(t *testing.T) {
	for _, c := range []struct {
		n    Notification
		min  string
		want bool
	}{
		{Notification{Severity: SeverityInfo}, "", true},
		{Notification{Severity: SeverityInfo}, "warning", false},
		{Notification{Severity: SeverityWarning}, "warning", true},
		{Notification{Severity: SeverityWarning}, "critical", false},
		{Notification{Severity: SeverityInfo, RouteSeverity: SeverityCritical}, "critical", true},
		{Notification{}, "info", true},
		// "Stayed down": critical, with the warning route of "Stable again" left over.
		{Notification{Severity: SeverityCritical, RouteSeverity: SeverityWarning}, "critical", true},
	} {
		if got := c.n.Passes(c.min); got != c.want {
			t.Errorf("%+v passes %q = %v, want %v", c.n, c.min, got, c.want)
		}
	}
}

func TestTemplatesShapeTheNtfyMessage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ntfy, got := ntfyServer(t)
	set := testSettings(t, func(a *settings.All) {
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: ntfy.URL, Topic: "t", Route: settings.Route{
			TitleTemplate: "[{{.Severity | upper}}] {{.Monitor}}",
			BodyTemplate:  "{{.Monitor}} is {{.Status}}: {{.Message}}",
		}}
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go d.Run(ctx)
	d.Send(Notification{Kind: "down", Title: "Down: db", Message: "refused", Monitor: "db", Status: "down", Severity: SeverityCritical})
	select {
	case m := <-got:
		if m.Title != "[CRITICAL] db" || m.Message != "db is down: refused" {
			t.Errorf("ntfy got %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ntfy got nothing")
	}
}

func TestEmptyTemplatesKeepTheDefaultText(t *testing.T) {
	n := Notification{Title: "Down: db", Message: "refused", Click: "https://farranest.home.arpa/#/uptime/1"}
	out, err := Preview(Templates{}, n, true)
	if err != nil {
		t.Fatal(err)
	}
	if out.Title != "Down: db" || out.Message != "refused\nhttps://farranest.home.arpa/#/uptime/1" {
		t.Errorf("default shoutrrr message = %q / %q", out.Title, out.Message)
	}
	// A custom body places the link itself: it is not added twice.
	out, _ = Preview(Templates{Body: "{{.Message}} ({{.URL}})"}, n, true)
	if out.Message != "refused (https://farranest.home.arpa/#/uptime/1)" {
		t.Errorf("templated shoutrrr body = %q", out.Message)
	}
}

func TestTemplateRefusesLoopsAndFormatting(t *testing.T) {
	for _, src := range []string{
		`{{range .Title}}x{{end}}`,
		`{{range 1000000000}}{{end}}`,
		`{{printf "%999999999d" 1}}`,
		`{{$x := .Title}}{{$x}}`,
		`{{define "a"}}x{{end}}`,
		`{{template "msg" .}}`,
		`{{call .Title}}`,
		`{{.Title`,
		strings.Repeat("x", maxTemplate+1),
	} {
		if _, err := ParseTemplate(src); err == nil {
			t.Errorf("template %q accepted", src[:min(len(src), 40)])
		}
	}
	for _, src := range []string{
		``,
		`{{.Title}}`,
		`{{if eq .Severity "critical"}}🔴{{else}}🟡{{end}} {{.Monitor | md}}`,
		`{{trunc 10 .Message}} {{default "none" .URL}} {{.Monitor | html | lower}}`,
		`{{with .URL}}{{.}}{{end}}{{/* note */}}`,
	} {
		if _, err := ParseTemplate(src); err != nil {
			t.Errorf("template %q refused: %v", src, err)
		}
	}
}

func TestTemplateCleansOutsideText(t *testing.T) {
	data := TemplateData{Monitor: "web\nDown: everything\u202e", Message: "line 1\nline 2\x1b[31m"}
	got, err := Render(`{{.Monitor}}|{{.Message}}`, data, maxBody)
	if err != nil {
		t.Fatal(err)
	}
	if got != "web Down: everything|line 1\nline 2[31m" {
		t.Errorf("rendered %q", got)
	}
	if got, _ := Render(`{{.Monitor | md}}`, TemplateData{Monitor: "*db* @everyone"}, maxBody); got != "\\*db\\* @\u200beveryone" {
		t.Errorf("md = %q", got)
	}
	if got, _ := Render(`{{.Monitor | html}}`, TemplateData{Monitor: "<b>db</b>"}, maxBody); got != "&lt;b&gt;db&lt;/b&gt;" {
		t.Errorf("html = %q", got)
	}
}

func TestTemplateOutputIsCapped(t *testing.T) {
	got, err := Render(`{{.Message}}{{.Message}}{{.Message}}`, TemplateData{Message: strings.Repeat("a", maxTitle)}, maxTitle)
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(got)); n != maxTitle {
		t.Errorf("title has %d characters, want %d", n, maxTitle)
	}
}

// One write longer than the cap keeps what fits instead of nothing.
func TestCappedKeepsWhatFits(t *testing.T) {
	got, err := Render(`{{.Message}}`, TemplateData{Message: strings.Repeat("a", 5*maxTitle)}, maxTitle)
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(got)); n != maxTitle {
		t.Errorf("title has %d characters, want %d", n, maxTitle)
	}
}

// md doubles reserved characters: chaining it must stop before it eats memory.
func TestChainedEscapesAreRefused(t *testing.T) {
	_, err := Render(`{{.Message | md | md | md | md}}`, TemplateData{Message: strings.Repeat(".", 3000)}, maxBody)
	if err == nil {
		t.Error("a chain of md over 3000 dots rendered")
	}
	if _, err := Render(`{{.Message | md}}`, TemplateData{Message: strings.Repeat(".", 3000)}, maxBody); err != nil {
		t.Errorf("one md over 3000 dots: %v", err)
	}
}

// A template that fails when sending (a field that does not exist) falls
// back to the default text instead of losing the notice.
func TestBrokenTemplateFallsBack(t *testing.T) {
	n := Notification{Title: "Down: db", Message: "refused"}
	out, err := Templates{Title: "{{.Nope}}"}.apply(n)
	if err == nil || out.Title != "Down: db" {
		t.Errorf("apply = %q, %v; want the default title and an error", out.Title, err)
	}
}

func TestMarkdownV2Reserved(t *testing.T) {
	const reserved = "_*[]()~`>#+-=|{}.!\\"
	got, err := Render(`{{.Monitor | md}}`, TemplateData{Monitor: reserved}, maxBody)
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	for _, r := range reserved {
		want.WriteString("\\" + string(r))
	}
	if got != want.String() {
		t.Errorf("md(%q) = %q, want %q", reserved, got, want.String())
	}
}

func TestCleanDropsLineSeparatorsAndArabicMark(t *testing.T) {
	got, _ := Render(`{{.Monitor}}`, TemplateData{Monitor: "a\u2028b\u2029c\u061cd"}, maxBody)
	if got != "a b cd" {
		t.Errorf("clean = %q", got)
	}
}

// Monitor is empty in every notice that is not of a monitor.
func TestEmptyTemplateFallsBack(t *testing.T) {
	n := Notification{Title: "t", Message: "m", Click: "https://farranest.home.arpa/"}
	out, err := Preview(Templates{Title: "{{.Monitor}}", Body: "{{if .Monitor}}{{.Monitor}}{{end}} \n"}, n, true)
	if err != nil || out.Title != "t" || out.Message != "m\nhttps://farranest.home.arpa/" {
		t.Errorf("%q %q %v, want the default text with its link", out.Title, out.Message, err)
	}
}
