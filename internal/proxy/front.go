package proxy

// tri answers a question that the proxy's configuration may leave open.
type tri int

const (
	no tri = iota
	maybe
	yes
)

// hostRoute is a way into a host, before choosing the one its front page
// takes. A proxy may declare several: a redirect from http, a path of its own.
type hostRoute struct {
	Route
	front tri // whether the front page goes this way
	rank  int // among those that serve it, the highest wins
}

func (h hostRoute) beats(o hostRoute) bool {
	if h.front != o.front {
		return h.front > o.front
	}
	return h.rank > o.rank
}

// pickRoutes keeps one route per host: the one that serves its front page.
// Protected is about that page, and only when no other way in could be open.
func pickRoutes(in []hostRoute) []Route {
	best := map[string]hostRoute{}
	var order []string
	for _, h := range in {
		b, ok := best[h.Host]
		if !ok {
			order = append(order, h.Host)
		}
		if !ok || h.beats(b) {
			best[h.Host] = h
		}
	}
	var out []Route
	for _, host := range order {
		b := best[host]
		rt := b.Route
		if b.front != yes {
			rt.Protected = false
		}
		rt.PathOnly = rt.PathOnly || b.front == no
		for _, h := range in {
			// Same rank: nothing says which one answers. maybe: some visitors
			// (an address, a header) go that way.
			if h.Host == host && !h.Protected && (h.front == maybe || h.front == yes && h.rank == b.rank) {
				rt.Protected = false
			}
		}
		if !rt.Protected {
			rt.Login = ""
		}
		out = append(out, rt)
	}
	return out
}
