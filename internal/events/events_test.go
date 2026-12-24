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
		go func() { h.Serve(w, httptest.NewRequestWithContext(ctx, "GET", "/", nil), user, nil); done <- true }()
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

// A page that falls behind is cut, so that it connects again and reads how things
// are; a part of Farranest only misses the event.
func TestPageThatFallsBehindIsCut(t *testing.T) {
	h := NewHub()
	page, _ := h.subscribe(sub{user: 1, page: true})
	inside, _ := h.Subscribe()
	for range cap(page) + 1 {
		h.Publish("monitor", 1)
	}
	for range cap(page) {
		<-page
		<-inside
	}
	if _, ok := <-page; ok {
		t.Fatal("the page goes on after a missed event")
	}
	h.Publish("monitor", 2)
	if ev := <-inside; string(ev.Data) != "2" {
		t.Fatalf("%s", ev.Data)
	}
}
