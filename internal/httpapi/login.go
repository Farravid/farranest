package httpapi

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/discovery"
	"github.com/farravid/farranest/internal/fleet"
)

const (
	loginLabel = "farranest.login"
	noLogin    = "none" // of the label and of a card: no sign-in, whatever the proxy says
	maxLogin   = 40     // characters of a sign-in service's name: it goes in a tooltip
)

// loginName tidies the name of a sign-in service: one line of printable text,
// or "none".
func loginName(raw string) string {
	raw = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(raw, ""))
	name := strings.Join(strings.Fields(raw), " ")
	if strings.EqualFold(name, noLogin) {
		return noLogin
	}
	return name
}

// labelLogin is a container's farranest.login. Its text is not Farranest's nor
// a person's: a longer name is cut.
func labelLogin(c fleet.ContainerView) string {
	name := loginName(c.Labels[loginLabel])
	if utf8.RuneCountInString(name) > maxLogin {
		name = strings.TrimSpace(string([]rune(name)[:maxLogin]))
	}
	return name
}

// loginOf is the sign-in a card shows: what a person said on it, else the
// label, else the proxy. Where the proxy asks, a label that names a service
// adds nothing: both are true, and the proxy's comes first.
func loginOf(person, label string, proxy *discovery.Login) *discovery.Login {
	if person == "" && label != noLogin && proxy != nil {
		return proxy
	}
	switch name := cmp.Or(person, label); {
	case name == "" || name == noLogin:
		return nil
	case proxy != nil && strings.EqualFold(name, proxy.Provider):
		return proxy
	default:
		return &discovery.Login{Provider: name, By: discovery.LoginApp}
	}
}

// ownApp tells the containers that are an app of their own, although cardOf
// counts them for the only card of their compose project: Farranest, the ones
// farranest.enable hides, and the ones that have, had or will have a card, by
// the rule of discovery.Docker or by what it found before: Docker does not list
// the ports of a stopped container.
func (s *Server) ownApp(ctx context.Context) func(fleet.ContainerView) bool {
	found := map[string]bool{}
	if rows, err := s.Store.DB.QueryContext(ctx, `SELECT container FROM discovered WHERE container<>''`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var name string
			if rows.Scan(&name) == nil {
				found[name] = true
			}
		}
	}
	hub := ""
	if s.Discovery != nil {
		hub = s.Discovery.HubContainer().Name
	}
	return func(c fleet.ContainerView) bool {
		l := c.Labels
		return c.MachineID == s.Fleet.LocalID() && (c.Name == hub || found[c.Name]) ||
			l["farranest.self"] == "true" || strings.EqualFold(l["farranest.enable"], "false") ||
			l["farranest.url"] != "" || l["farranest.name"] != "" ||
			slices.ContainsFunc(c.Ports, func(p string) bool { return strings.HasSuffix(p, "/tcp") })
	}
}

// labelLogins is the farranest.login of each card, from its own container or,
// after it, from the helpers of its app (cardOf, without ownApp).
func labelLogins(cs []fleet.ContainerView, ownApp func(fleet.ContainerView) bool) map[int64]string {
	cs = slices.Clone(cs)
	slices.SortStableFunc(cs, func(a, b fleet.ContainerView) int {
		if (a.ServiceID != nil) != (b.ServiceID != nil) {
			if a.ServiceID != nil {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	card := cardOf(cs)
	out := map[int64]string{}
	for _, c := range cs {
		if name := labelLogin(c); name != "" && (c.ServiceID != nil || !ownApp(c)) {
			if id := card(c); id != 0 && out[id] == "" {
				out[id] = name
			}
		}
	}
	return out
}

// hubLogin is the farranest.login of Farranest's own container, which has no
// monitor to tie it to its card.
func (s *Server) hubLogin(cs []fleet.ContainerView) string {
	hub := s.hubContainer()
	if hub == nil {
		return ""
	}
	for _, c := range cs {
		if c.MachineID == s.Fleet.LocalID() && c.Name == hub.Name {
			return labelLogin(c)
		}
	}
	return ""
}
