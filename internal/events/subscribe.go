package events

// Subscribe lets a part of Farranest follow the same events the web gets (the
// homelab map rebuilds on them). Call the returned func to stop; like web
// clients, a slow subscriber misses events rather than blocking Publish.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	return h.subscribe(0)
}
