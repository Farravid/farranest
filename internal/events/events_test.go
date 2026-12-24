package events

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// PublishTo reaches every page of its person and nobody else, keys included.
func TestPublishToOnePerson(t *testing.T) {
	h := NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := map[string]*httptest.ResponseRecorder{}
	done := make(chan bool)
	for name, user := range map[string]int64{"sam's laptop": 1, "sam's phone": 1, "robin": 2, "a key": 0} {
		w := httptest.NewRecorder()
		got[name] = w
		go func() { h.Serve(w, httptest.NewRequestWithContext(ctx, "GET", "/", nil), user); done <- true }()
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		h.mu.Lock()
		n := len(h.subs)
		h.mu.Unlock()
		if n == 4 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("not everybody connected")
		}
	}
	h.PublishTo(1, "chat-turn", "private")
	h.PublishTo(0, "chat-turn", "nobody's")
	h.Publish("monitor", "for all")
	time.Sleep(50 * time.Millisecond)
	cancel()
	for range got {
		<-done
	}
	for name, w := range got {
		body := w.Body.String()
		if strings.Contains(body, "private") != strings.HasPrefix(name, "sam") || !strings.Contains(body, "for all") || strings.Contains(body, "nobody") {
			t.Errorf("%s got %q", name, body)
		}
	}
}
