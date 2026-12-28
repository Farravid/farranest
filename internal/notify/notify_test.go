package notify

import (
	"context"
	"encoding/json"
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

// ntfy down retries each notice for ~40 s: the webhook must still get every
// notice at once, not one every 40 s behind it.
func TestChannelDownDoesNotDelayTheOthers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) }))
	defer ntfy.Close()
	var got atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got.Add(1) }))
	defer hook.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var key [32]byte
	box, _ := secrets.New(secrets.Keys{Seal: key})
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	set.Update(ctx, func(a *settings.All) error {
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: ntfy.URL, Topic: "farranest"}
		a.Notifications.Webhook = settings.Webhook{Enabled: true, URL: hook.URL}
		return nil
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go d.Run(ctx)
	for _, title := range []string{"Down: ntfy", "Down: AdGuard", "Down: Kuma"} {
		d.Send(Notification{Kind: "down", Title: title, Severity: SeverityCritical})
	}
	deadline := time.Now().Add(5 * time.Second)
	for got.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := got.Load(); n != 3 {
		t.Fatalf("webhook got %d of 3 notices while ntfy was down", n)
	}
}

func TestSendUsesNoticeLanguage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	titles, buttons := make(chan string, 1), make(chan string, 1)
	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			Title   string
			Actions []Action
		}
		json.NewDecoder(r.Body).Decode(&m)
		titles <- m.Title
		for _, a := range m.Actions {
			buttons <- a.Label
		}
	}))
	defer ntfy.Close()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var key [32]byte
	box, _ := secrets.New(secrets.Keys{Seal: key})
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	set.Update(ctx, func(a *settings.All) error {
		a.General.Language = "es"
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: ntfy.URL, Topic: "farranest"}
		return nil
	})
	d := NewDispatcher(set, outbound.New(), false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go d.Run(ctx)
	d.Send(Notification{Kind: "down", Title: "Down: web", Severity: SeverityCritical,
		Actions: []Action{{Action: "view", Label: "Review it", URL: "https://farranest.example.com/"}}})
	select {
	case got := <-titles:
		if !strings.Contains(got, "web") || strings.HasPrefix(got, "Down") {
			t.Errorf("ntfy title = %q, want it in Spanish", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ntfy got nothing")
	}
	if got := <-buttons; got != "Revisarlo" {
		t.Errorf("button = %q, want it in Spanish", got)
	}
}
