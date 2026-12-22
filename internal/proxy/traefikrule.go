package proxy

import (
	"regexp"
	"strings"
)

var traefikToken = regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\]|\\\\.)*\"|&&|\\|\\||[!(),]|[A-Za-z]+")

// traefikFront reports whether a router rule takes the front page of host.
// It is maybe when the rule also looks at the visitor (address, headers…).
//
// https://doc.traefik.io/traefik/reference/routing-configuration/http/routing/rules-and-priority/
func traefikFront(rule, host string) tri {
	p := &ruleParser{toks: traefikToken.FindAllString(rule, -1), host: host}
	return p.or()
}

type ruleParser struct {
	toks []string
	host string
}

func (p *ruleParser) accept(t string) bool {
	if len(p.toks) > 0 && p.toks[0] == t {
		p.toks = p.toks[1:]
		return true
	}
	return false
}

func (p *ruleParser) or() tri {
	out := p.and()
	for p.accept("||") {
		out = max(out, p.and())
	}
	return out
}

func (p *ruleParser) and() tri {
	out := p.term()
	for p.accept("&&") {
		out = min(out, p.term())
	}
	return out
}

func (p *ruleParser) term() tri {
	if p.accept("!") {
		return yes - p.term()
	}
	if p.accept("(") {
		out := p.or()
		p.accept(")")
		return out
	}
	if len(p.toks) == 0 {
		return maybe
	}
	name := p.toks[0]
	p.toks = p.toks[1:]
	var args []string
	if p.accept("(") {
		for len(p.toks) > 0 && !p.accept(")") {
			if t := p.toks[0]; t != "," {
				args = append(args, strings.Trim(t, "`\""))
			}
			p.toks = p.toks[1:]
		}
	}
	out := no
	for _, a := range args {
		switch strings.ToLower(name) {
		case "host":
			if strings.EqualFold(a, p.host) {
				return yes
			}
		case "path", "pathprefix":
			if a == "/" {
				return yes
			}
		case "pathregexp":
			re, err := regexp.Compile(a)
			if err != nil {
				return maybe
			}
			if re.MatchString("/") {
				return yes
			}
		default:
			out = maybe
		}
	}
	return out
}

// traefikGuards are the middlewares that ask for a sign-in, and the ones that
// only redirect, by qualified name ("authelia@docker").
type traefikGuards struct {
	auth     map[string]string // who it asks, "" for a password of Traefik itself
	redirect map[string]bool
	chains   map[string][]string
}

func newTraefikGuards() traefikGuards {
	return traefikGuards{map[string]string{}, map[string]bool{}, map[string][]string{}}
}

// follow visits names, declared in provider, and what their chains hold.
func (g traefikGuards) follow(names []string, provider string, depth int, visit func(name string)) {
	for _, m := range names {
		if m = strings.ToLower(strings.TrimSpace(m)); !strings.Contains(m, "@") {
			m += "@" + strings.ToLower(provider)
		}
		visit(m)
		if depth < 8 {
			g.follow(g.chains[m], providerOf(m), depth+1, visit)
		}
	}
}

// apply sets what a router's middlewares mean for its route.
func (g traefikGuards) apply(rt *Route, names []string, provider string) (redirects bool) {
	g.follow(names, provider, 0, func(m string) {
		redirects = redirects || g.redirect[m]
		if login, ok := g.auth[m]; ok {
			rt.Protected = true
			if rt.Login == "" {
				rt.Login = login
			}
		}
	})
	return redirects
}

// traefikRoutes gives one candidate per host of a router's rule. Between
// routers that take the same page, one that does not just redirect goes
// first, then the one with TLS, then Traefik's priority: the longest rule
// unless one is set.
func traefikRoutes(rt Route, rule string, priority int, redirects bool) []hostRoute {
	if priority == 0 {
		priority = len(rule)
	}
	rank := min(priority, 1<<30)
	if rt.Scheme == "https" {
		rank += 1 << 31
	}
	if !redirects {
		rank += 1 << 32
	}
	var out []hostRoute
	for _, host := range traefikHosts(rule) {
		rt.Host = host
		out = append(out, hostRoute{Route: rt, front: traefikFront(rule, host), rank: rank})
	}
	return out
}
