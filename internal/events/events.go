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
}

type Hub struct {
	mu   sync.Mutex
	subs map[chan Event]int64 // the person each one belongs to; 0 = nobody
}

func NewHub() *Hub { return &Hub{subs: map[chan Event]int64{}} }

// Publish never blocks: a client whose buffer is full misses the event and
// resynchronises on its next query.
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
	ev := Event{Type: typ, Data: b}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c, user := range h.subs {
		if only != 0 && user != only {
			continue
		}
		select {
		case c <- ev:
		default:
		}
	}
}

func (h *Hub) subscribe(user int64) (chan Event, func()) {
	c := make(chan Event, 256)
	h.mu.Lock()
	h.subs[c] = user
	h.mu.Unlock()
	return c, func() {
		h.mu.Lock()
		delete(h.subs, c)
		h.mu.Unlock()
	}
}

// Serve sends the events to a client; user is the person it belongs to, 0 for a key.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, user int64) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	c, cancel := h.subscribe(user)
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
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case ev := <-c:
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, ev.Data)
			fl.Flush()
		}
	}
}
