package notify

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

func TestShoutrrrSendMapsNotification(t *testing.T) {
	var gotURL, gotMsg string
	var gotParams map[string]string
	out := outbound.New()
	s := &Shoutrrr{ID: "a1", URL: "telegram://tok@telegram?chats=1", Out: out,
		send: func(_ context.Context, u, m string, p map[string]string) error {
			gotURL, gotMsg, gotParams = u, m, p
			return nil
		}}
	err := s.Send(context.Background(), Notification{
		Title: "Down: db", Message: "db is down", Click: "https://farranest.home.arpa/#/approvals/3",
		Priority: 5, Actions: []Action{{Action: "http", Label: "Approve", URL: "https://x/approve"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotURL != s.URL || gotParams["title"] != "Down: db" || len(gotParams) != 1 {
		t.Fatalf("url=%q params=%v", gotURL, gotParams)
	}
	if want := "db is down\nhttps://farranest.home.arpa/#/approvals/3"; gotMsg != want {
		t.Fatalf("message = %q, want %q", gotMsg, want)
	}
	if strings.Contains(gotMsg, "approve\"") || strings.Contains(gotMsg, "https://x/approve") {
		t.Fatal("approval actions must not be sent")
	}
	if s.Name() != "shoutrrr:a1" {
		t.Fatalf("name = %q", s.Name())
	}
}

func TestShoutrrrGenericAgainstHTTPTest(t *testing.T) {
	body := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body <- string(b)
	}))
	defer srv.Close()
	s := &Shoutrrr{ID: "g", URL: "generic+" + srv.URL + "/hook", Out: outbound.New()}
	if err := s.Send(context.Background(), Notification{Title: "T", Message: "hello world"}); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-body:
		if !strings.Contains(b, "hello world") {
			t.Fatalf("body = %q", b)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("httptest got nothing")
	}
}

func TestValidateShoutrrrURL(t *testing.T) {
	if err := ValidateShoutrrrURL("generic+http://127.0.0.1:1/x"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "nonsense", "nosuchservice://x", "telegram://"} {
		if err := ValidateShoutrrrURL(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func shoutrrrSettings(t *testing.T, ctx context.Context) *settings.Service {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var key [32]byte
	box, _ := secrets.New(secrets.Keys{Seal: key})
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestDispatcherShoutrrrLaneIndependent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) }))
	defer bad.Close()
	var got atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got.Add(1) }))
	defer hook.Close()
	set := shoutrrrSettings(t, ctx)
	sealed, _ := set.Seal(settings.FieldShoutrrrURL, "generic+"+bad.URL+"/hook")
	set.Update(ctx, func(a *settings.All) error {
		a.Notifications.Webhook = settings.Webhook{Enabled: true, URL: hook.URL}
		a.Notifications.Shoutrrr = []settings.ShoutrrrConf{{ID: "x", Name: "x", URL: sealed, Enabled: true}}
		return nil
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go d.Run(ctx)
	for i := 0; i < 3; i++ {
		d.Send(Notification{Kind: "down", Title: "t", Severity: SeverityCritical})
	}
	deadline := time.Now().Add(5 * time.Second)
	for got.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := got.Load(); n != 3 {
		t.Fatalf("webhook got %d of 3 while shoutrrr failed", n)
	}
}

func TestDestinationsHideShoutrrrSecrets(t *testing.T) {
	ctx := context.Background()
	set := shoutrrrSettings(t, ctx)
	sealed, _ := set.Seal(settings.FieldShoutrrrURL, "telegram://SECRETTOKEN123@telegram?chats=42")
	set.Update(ctx, func(a *settings.All) error {
		a.Notifications.Shoutrrr = []settings.ShoutrrrConf{{ID: "x", Name: "x", URL: sealed, Enabled: true}}
		return nil
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	dests := d.destinations()
	if len(dests) != 1 || dests[0].Destination != "api.telegram.org" {
		t.Fatalf("destinations = %+v", dests)
	}
	for _, x := range dests {
		if strings.Contains(x.URL+x.Destination+x.Purpose, "SECRETTOKEN123") {
			t.Fatalf("secret leaked: %+v", x)
		}
	}
}

func TestShoutrrrSendErrorHidesURL(t *testing.T) {
	s := &Shoutrrr{ID: "e", URL: "telegram://SECRETTOKEN123@telegram?chats=1", Out: outbound.New(),
		send: func(context.Context, string, string, map[string]string) error {
			return errors.New("post https://api.telegram.org/botSECRETTOKEN123/send: boom")
		}}
	err := s.Send(context.Background(), Notification{Message: "m"})
	if err == nil || strings.Contains(err.Error(), "SECRETTOKEN123") {
		t.Fatalf("err = %v", err)
	}
}

func TestShoutrrrPutsTheTitleInTheMessageOfServicesWithoutOne(t *testing.T) {
	const alone, titled = "refused", "Down: db\nrefused"
	for url, want := range map[string]string{
		"googlechat://chat.googleapis.com/v1/spaces/x/messages?key=k&token=t": titled,
		"hangouts://chat.googleapis.com/v1/spaces/x/messages?key=k&token=t":   titled,
		"rocketchat://chat.example.com/a/b":                                   titled,
		"wecom://key":                                                         titled,
		"mqtt://broker.example.com/topic":                                     titled,
		"mqtts://broker.example.com/topic":                                    titled,
		"logger://":                                                           titled,
		"generic://hook.example.com/x":                                        titled,
		"generic+https://hook.example.com/x?Template=json":                    alone,
		"ifttt://key?events=e":                                                titled,
		"ifttt://key?events=e&titlevalue=1":                                   alone,
		"telegram://tok@telegram?chats=1":                                     alone,
	} {
		var got string
		s := &Shoutrrr{ID: "a", URL: url, Out: outbound.New(), send: func(_ context.Context, _, m string, _ map[string]string) error {
			got = m
			return nil
		}}
		n := Notification{Title: "Down: db", Message: "refused"}
		if s.Send(context.Background(), n); got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
		n.bodyTemplated = true
		if s.Send(context.Background(), n); got != alone {
			t.Errorf("%s with a body template: %q", url, got)
		}
	}
}
