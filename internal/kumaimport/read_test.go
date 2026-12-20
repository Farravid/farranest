package kumaimport

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const fixture = "testdata/kuma-2.5.13.db"

// copyFixture mirrors what the API does: the importer reads its own copy.
func copyFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "kuma.db")
	os.WriteFile(p, b, 0o600)
	return p
}

func readFixture(t *testing.T) *Kuma {
	t.Helper()
	k, err := Read(context.Background(), copyFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestReadFixture(t *testing.T) {
	k := readFixture(t)
	if len(k.Monitors) != 17 || len(k.Notifications) != 11 || len(k.Maintenance) != 7 {
		t.Fatalf("read %d monitors, %d notifications, %d maintenance", len(k.Monitors), len(k.Notifications), len(k.Maintenance))
	}
	var web, media, docker *Monitor
	for i := range k.Monitors {
		switch k.Monitors[i].ID {
		case 1:
			web = &k.Monitors[i]
		case 12:
			media = &k.Monitors[i]
		case 9:
			docker = &k.Monitors[i]
		}
	}
	if web.URL != "https://www.example.com/" || web.Interval != 60 || web.MaxRetries != 2 || web.Timeout != 48 || len(web.Tags) != 2 || len(web.NotificationIDs) != 2 {
		t.Fatalf("website: %+v", web)
	}
	if media.Active || media.Parent != 11 {
		t.Fatalf("media: %+v", media)
	}
	if docker.DockerHost != "local" {
		t.Fatalf("docker host: %+v", docker)
	}
	if k.Maintenance[0].StartDate != "2027-01-10 02:00:00" || k.Maintenance[2].Weekdays[0] != 0 {
		t.Fatalf("maintenance: %+v", k.Maintenance[:3])
	}
}

// The whole fixture: what is created, what is skipped and why.
func TestPlanFixture(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	p := Build(readFixture(t), Existing{}, berlin, now)
	got := map[int64]string{}
	for _, it := range p.Report.Monitors {
		got[it.KumaID] = it.Action + ":" + it.Reason
	}
	want := map[int64]string{
		1: "create:", 2: "create:", 3: "create:", 4: "create:", 5: "skip:json_query_unsupported", 6: "create:", 7: "create:",
		8: "create:", 9: "create:", 10: "create:", 11: "skip:group_as_tag", 12: "create:", 13: "create:",
		14: "skip:unsupported_type", 15: "skip:unsupported_type", 16: "create:", 17: "skip:unsupported_type",
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("monitor %d: %s, want %s", id, got[id], w)
		}
	}
	got = map[int64]string{}
	for _, it := range p.Report.Notifications {
		got[it.KumaID] = it.Action + ":" + it.Reason + ":" + it.As
	}
	want = map[int64]string{
		1: "create::ntfy", 2: "create::telegram", 3: "create::discord", 4: "create::slack", 5: "create::smtp", 6: "create::gotify",
		7: "create::pushover", 8: "create::generic", 9: "skip:no_equivalent:", 10: "create::matrix", 11: "create::mattermost",
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("notification %d: %s, want %s", id, got[id], w)
		}
	}
	var acts []string
	for _, it := range p.Report.Maintenance {
		acts = append(acts, it.Action+":"+it.Reason+":"+it.As)
	}
	wantM := []string{"create::none", "create::daily", "create::weekly", "skip:strategy_unsupported:", "skip:strategy_unsupported:", "skip:maintenance_inactive:", "skip:maintenance_no_monitors:"}
	if len(acts) != len(wantM) {
		t.Fatalf("maintenance: %v", acts)
	}
	for i := range wantM {
		if acts[i] != wantM[i] {
			t.Errorf("maintenance %d: %s, want %s", i+1, acts[i], wantM[i])
		}
	}
	// Router firmware: 02:00 in Berlin (UTC+1 in January).
	w := p.Windows[0].Window
	if w.StartsAt.UTC().Format(time.RFC3339) != "2027-01-10T01:00:00Z" || w.EndsAt.Sub(w.StartsAt) != 2*time.Hour || len(p.Windows[0].KumaMonitors) != 2 {
		t.Fatalf("single window: %+v", p.Windows[0])
	}
	// Nightly backup: 03:00 UTC, 30 minutes, every day.
	if w := p.Windows[1].Window; w.StartsAt.UTC().Format("15:04") != "03:00" || w.EndsAt.Sub(w.StartsAt) != 30*time.Minute {
		t.Fatalf("daily window: %+v", w)
	}
	// Weekly patching: Sunday 04:00 in the server's zone (Berlin here).
	if w := p.Windows[2].Window; w.StartsAt.In(berlin).Weekday() != time.Sunday || w.StartsAt.In(berlin).Hour() != 4 || !hasNote(p.Report.Maintenance[2], "timezone_server", "") {
		t.Fatalf("weekly window: %+v", w)
	}
}

func TestFixtureNotificationURLs(t *testing.T) {
	p := Build(readFixture(t), Existing{}, time.UTC, now)
	urls := map[string]string{}
	for _, c := range p.Channels {
		urls[c.Name] = c.URL
	}
	want := map[string]string{
		"ntfy home":  "ntfy://ntfy.example.com/homelab-alerts?priority=4&token=tk_exampletoken",
		"Telegram":   "telegram://123456:TEST-telegram-token@telegram?chats=-1001234567890",
		"Discord":    "discord://TEST-discord-token@123456789012345678?username=Kuma",
		"Slack":      "slack://hook:T00000000-B00000000-XXXXXXXXXXXXXXXXXXXXXXXX@webhook",
		"Email":      "smtp://alerts%40example.com:smtp-test-pass@smtp.example.com:587/?encryption=Auto&fromaddress=Kuma+%3Calerts%40example.com%3E&toaddresses=ops%40example.com%2Cboss%40example.com",
		"Gotify":     "gotify://gotify.example.com/AbCdEfGhIjKlMnO?priority=8",
		"Pushover":   "pushover://Token:aTestAppToken@uTestUserKey?devices=phone",
		"Webhook":    "generic+https://hooks.example.com/kuma?template=json",
		"Matrix":     "matrix://:syt_test@matrix.example.com?rooms=%21room%3Aexample.com",
		"Mattermost": "mattermost://kuma@mattermost.example.com/testhookid/alerts",
	}
	for name, w := range want {
		if urls[name] != w {
			t.Errorf("%s:\n got %s\nwant %s", name, urls[name], w)
		}
	}
	for _, c := range p.Channels {
		if c.Name == "Matrix" && c.Enabled {
			t.Error("Matrix was off in Kuma")
		}
	}
}

func TestReadRefusesOtherFiles(t *testing.T) {
	dir := t.TempDir()
	text := filepath.Join(dir, "a.db")
	os.WriteFile(text, []byte("hello, this is not a database"), 0o600)
	if _, err := Read(context.Background(), text); !errors.Is(err, ErrNotKuma) {
		t.Fatalf("text file: %v", err)
	}
	other := filepath.Join(dir, "b.db")
	db, _ := sql.Open("sqlite", other)
	db.Exec(`CREATE TABLE things(id INTEGER)`)
	db.Close()
	if _, err := Read(context.Background(), other); !errors.Is(err, ErrNotKuma) {
		t.Fatalf("other sqlite: %v", err)
	}
	old := filepath.Join(dir, "c.db")
	db, _ = sql.Open("sqlite", old)
	db.Exec(`CREATE TABLE monitor(id INTEGER, name TEXT)`)
	db.Exec(`CREATE TABLE notification(id INTEGER, config TEXT)`)
	db.Close()
	if _, err := Read(context.Background(), old); !errors.Is(err, ErrTooOld) {
		t.Fatalf("kuma 1.x: %v", err)
	}
}

// A view named like a Kuma table is not read: only real tables count.
func TestReadIgnoresViews(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v.db")
	db, _ := sql.Open("sqlite", p)
	db.Exec(`CREATE TABLE knex_migrations(name TEXT)`)
	db.Exec(`CREATE TABLE notification(id INTEGER, config TEXT)`)
	db.Exec(`CREATE VIEW monitor AS SELECT 1 AS id`)
	db.Close()
	if _, err := Read(context.Background(), p); !errors.Is(err, ErrNotKuma) {
		t.Fatalf("view: %v", err)
	}
}

func sampleNotifications() []Notification {
	return []Notification{
		{ID: 1, Name: "ntfy basic", Active: true, Config: map[string]any{"type": "ntfy", "ntfyserverurl": "http://ntfy.home.arpa:8080", "ntfytopic": "t", "ntfyAuthenticationMethod": "usernamePassword", "ntfyusername": "u", "ntfypassword": "p"}},
		{ID: 2, Name: "tg thread", Active: true, Config: map[string]any{"type": "telegram", "telegramBotToken": "1:abc", "telegramChatID": "-100", "telegramMessageThreadID": "7", "telegramSendSilently": true}},
		{ID: 3, Name: "smtp tls", Active: true, Config: map[string]any{"type": "smtp", "smtpHost": "smtp.example.com", "smtpPort": float64(465), "smtpSecure": true, "smtpFrom": "a@example.com", "smtpTo": "b@example.com"}},
		{ID: 4, Name: "hook headers", Active: true, Config: map[string]any{"type": "webhook", "webhookURL": "http://192.0.2.5:8123/api/webhook/x", "webhookAdditionalHeaders": `{"Authorization":"Bearer t"}`, "webhookContentType": "custom", "webhookCustomBody": "{}"}},
		{ID: 5, Name: "gchat", Active: true, Config: map[string]any{"type": "GoogleChat", "googleChatWebhookURL": "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t"}},
		{ID: 6, Name: "pb", Active: true, Config: map[string]any{"type": "pushbullet", "pushbulletAccessToken": "o.abcdefghijklmnopqrstuvwxyz012345"}},
		{ID: 7, Name: "no token", Active: true, Config: map[string]any{"type": "telegram", "telegramChatID": "1"}},
		{ID: 9, Name: "bad gotify", Active: true, Config: map[string]any{"type": "gotify", "gotifyserverurl": "https://gotify.example.com", "gotifyapplicationToken": "short"}},
		{ID: 8, Name: "line", Active: true, Config: map[string]any{"type": "line", "lineChannelAccessToken": "x"}},
	}
}

func TestSampleNotifications(t *testing.T) {
	p := build(&Kuma{Notifications: sampleNotifications()}, Existing{})
	want := map[int64]string{
		1: "ntfy://u:p@ntfy.home.arpa:8080/t?disabletls=yes",
		2: "telegram://1:abc@telegram?chats=-100%3A7&notification=no",
		3: "smtp://smtp.example.com:465/?auth=None&encryption=ImplicitTLS&fromaddress=a%40example.com&toaddresses=b%40example.com&usestarttls=no",
		4: "generic+http://192.0.2.5:8123/api/webhook/x?%40Authorization=Bearer+t&template=json",
		5: "googlechat://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t",
		6: "pushbullet://o.abcdefghijklmnopqrstuvwxyz012345",
	}
	for id, w := range want {
		it, pc := channelItem(t, p, id)
		if pc == nil || pc.URL != w {
			t.Errorf("%d %s: %+v %+v\nwant %s", id, it.Name, it, pc, w)
		}
	}
	if it, _ := channelItem(t, p, 7); it.Reason != "missing_fields" {
		t.Errorf("no token: %+v", it)
	}
	if it, _ := channelItem(t, p, 9); it.Reason != "invalid" || len(it.Notes) != 0 {
		t.Errorf("bad gotify: %+v", it)
	}
	if it, _ := channelItem(t, p, 8); it.Reason != "no_equivalent" {
		t.Errorf("line: %+v", it)
	}
	if it, _ := channelItem(t, p, 4); !hasNote(it, "webhook_format", "") || !hasNote(it, "option_ignored", "webhookCustomBody") {
		t.Errorf("webhook notes: %+v", it.Notes)
	}
}

// Int fields outside 32 bits read as 0 rather than wrapping where int is 32
// bits (CodeQL go/incorrect-integer-conversion).
func TestRowIntBounds(t *testing.T) {
	r := row{"port": "22", "interval": "4294967296", "maxretries": int64(-1 << 40), "interval_day": " 7 "}
	for k, want := range map[string]int{"port": 22, "interval": 0, "maxretries": 0, "interval_day": 7, "missing": 0} {
		if got := r.n(k); got != want {
			t.Errorf("n(%q) = %d, want %d", k, got, want)
		}
	}
}
