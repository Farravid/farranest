// Package events fans out live updates to SSE clients.
package events

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type Event struct {
	Type string
	Data []byte
	// private: it is of one person, not for whoever may read.
	private bool
}

type Hub struct {
	mu   sync.Mutex
	subs map[chan Event]sub
}

type sub struct {
	user int64 // the person it belongs to; 0 = nobody
	page bool  // a web client, which connects again when it is cut
}

func NewHub() *Hub { return &Hub{subs: map[chan Event]sub{}} }

// Publish never blocks. A page whose buffer is full is cut: it connects again and
// asks for how things are, where a missed event would leave it wrong. A part of
// Farranest misses the event.
func (h *Hub) Publish(typ string, data any) { h.publish(typ, data, 0) }

// PublishTo is Publish for the pages of one person only.
func (h *Hub) PublishTo(user int64, typ string, data any) {
	if user != 0 {
		h.publish(typ, data, user)
	}
}

func (h *Hub) publish(typ string, data any, only int64) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	ev := Event{Type: typ, Data: b, private: only != 0}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c, who := range h.subs {
		if only != 0 && who.user != only {
			continue
		}
		select {
		case c <- ev:
		default:
			if who.page {
				delete(h.subs, c)
				close(c)
			}
		}
	}
}

func (h *Hub) subscribe(who sub) (chan Event, func()) {
	c := make(chan Event, 256)
	h.mu.Lock()
	h.subs[c] = who
	h.mu.Unlock()
	return c, func() {
		h.mu.Lock()
		delete(h.subs, c)
		h.mu.Unlock()
	}
}

// Serve sends the events to a client; user is the person it belongs to, 0 for a
// key. live says whether they are still signed in (nil: nothing to ask): it is
// asked before anything of theirs goes out, and now and then.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, user int64, live func() bool) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	c, cancel := h.subscribe(sub{user: user, page: true})
	defer cancel()
	fmt.Fprintf(w, "retry: 5000\n: connected\n\n")
	fl.Flush()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if live != nil && !live() {
				return
			}
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case ev, ok := <-c:
			if !ok || ev.private && live != nil && !live() {
				return
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, ev.Data)
			fl.Flush()
		}
	}
}
