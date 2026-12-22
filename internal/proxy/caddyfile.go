package proxy

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
)

type cfNode struct {
	tokens   []string
	children []*cfNode
}

// tokenizeCaddyfile splits comment-free source into lines of tokens, honouring
// quotes, backticks and braces (each brace is its own token).
func tokenizeCaddyfile(src string) [][]string {
	var lines [][]string
	var line []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			line = append(line, cur.String())
			cur.Reset()
		}
	}
	endLine := func() {
		flush()
		if len(line) > 0 {
			lines = append(lines, line)
		}
		line = nil
	}
	var quote rune
	for i, r := range src {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '`':
			quote = r
		case r == '\n':
			endLine()
		case r == ' ' || r == '\t' || r == '\r':
			flush()
		case r == '{' || r == '}':
			// "{$ENV}" or "{http.request.host}" placeholders stay one token.
			if r == '{' && i+1 < len(src) && src[i+1] != ' ' && src[i+1] != '\n' && src[i+1] != '\r' && src[i+1] != '\t' {
				cur.WriteRune(r)
				continue
			}
			if r == '}' && cur.Len() > 0 && strings.Contains(cur.String(), "{") {
				cur.WriteRune(r)
				continue
			}
			flush()
			line = append(line, string(r))
		default:
			cur.WriteRune(r)
		}
	}
	endLine()
	return lines
}

func parseCaddyTree(src string) []*cfNode {
	// Comments: drop everything after an unquoted '#' that starts a token.
	var b strings.Builder
	for _, l := range strings.Split(src, "\n") {
		if i := commentStart(l); i >= 0 {
			l = l[:i]
		}
		b.WriteString(l)
		b.WriteByte('\n')
	}
	lines := tokenizeCaddyfile(b.String())
	root := &cfNode{}
	stack := []*cfNode{root}
	for _, toks := range lines {
		// A line may close blocks first ("}") and/or open one at its end ("... {").
		for len(toks) > 0 && toks[0] == "}" {
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			toks = toks[1:]
		}
		if len(toks) == 0 {
			continue
		}
		opens := toks[len(toks)-1] == "{"
		if opens {
			toks = toks[:len(toks)-1]
		}
		closes := len(toks) > 0 && toks[len(toks)-1] == "}"
		if closes {
			toks = toks[:len(toks)-1]
		}
		n := &cfNode{tokens: toks}
		parent := stack[len(stack)-1]
		parent.children = append(parent.children, n)
		if opens && !closes {
			stack = append(stack, n)
		}
	}
	return root.children
}

func commentStart(l string) int {
	inQ := false
	for i, r := range l {
		switch {
		case r == '"':
			inQ = !inQ
		case r == '#' && !inQ && (i == 0 || l[i-1] == ' ' || l[i-1] == '\t'):
			return i
		}
	}
	return -1
}

type cfScope struct {
	upstream  string
	protected bool
	login     string // who forward_auth asks, if known
}

// protect marks the scope behind a forward_auth that asks login.
func (sc *cfScope) protect(login string) {
	sc.protected = true
	if sc.login == "" {
		sc.login = login
	}
}

// forwardAuth finds the first forward_auth in nodes and who it asks.
func forwardAuth(nodes []*cfNode) (login string, found bool) {
	for _, n := range nodes {
		if len(n.tokens) > 0 && n.tokens[0] == "forward_auth" {
			return caddyLogin(n), true
		}
		if login, found = forwardAuth(n.children); found {
			return login, true
		}
	}
	return "", false
}

// caddyLogin names the service a forward_auth directive asks, from its
// upstream (on its line or in `to`) and its uri.
func caddyLogin(n *cfNode) string {
	target := strings.Join(n.tokens[1:], " ")
	for _, c := range n.children {
		if len(c.tokens) > 1 && (c.tokens[0] == "uri" || c.tokens[0] == "to") {
			target += " " + strings.Join(c.tokens[1:], " ")
		}
	}
	return catalog.Login(target)
}

func firstUpstream(toks []string) string {
	for _, t := range toks[1:] {
		if strings.HasPrefix(t, "@") || strings.HasPrefix(t, "/") || t == "*" || strings.HasPrefix(t, "{") {
			continue
		}
		return t
	}
	return ""
}

// ParseCaddyfile lists the hosts a Caddyfile serves, with their upstream and
// whether forward_auth guards them. Global options, snippets and imports of
// other files are skipped; imports of local snippets are followed for forward_auth.
func ParseCaddyfile(src string) []Route {
	top := parseCaddyTree(src)
	authSnippets := map[string]string{} // snippet with forward_auth -> who it asks
	for _, n := range top {
		if len(n.tokens) == 1 && strings.HasPrefix(n.tokens[0], "(") {
			if login, ok := forwardAuth(n.children); ok {
				authSnippets[strings.Trim(n.tokens[0], "()")] = login
			}
		}
	}
	var out []Route
	seen := map[string]bool{}
	add := func(host, scheme string, sc cfScope) {
		if host == "" || strings.Contains(host, "*") || seen[host] {
			return
		}
		seen[host] = true
		out = append(out, Route{Host: host, Scheme: scheme, Upstream: sc.upstream, Protected: sc.protected, Login: sc.login})
	}
	for _, n := range top {
		if len(n.tokens) == 0 || strings.HasPrefix(n.tokens[0], "(") || n.tokens[0] == "import" || n.tokens[0] == "&(" {
			continue // global options, snippet or file import
		}
		// Site addresses: "a.com, b.com" or "a.com b.com".
		var addrs []string
		for _, t := range n.tokens {
			for _, a := range strings.Split(t, ",") {
				if a = strings.TrimSpace(a); a != "" {
					addrs = append(addrs, a)
				}
			}
		}
		matchers := map[string][]string{}
		root := cfScope{}
		scopes := map[string]*cfScope{}
		var order []string // of scopes: the first one with a host decides
		var walk func(nodes []*cfNode, sc *cfScope)
		walk = func(nodes []*cfNode, sc *cfScope) {
			for _, c := range nodes {
				if len(c.tokens) == 0 {
					continue
				}
				switch d := c.tokens[0]; {
				case d == "forward_auth":
					sc.protect(caddyLogin(c))
				case d == "import" && len(c.tokens) > 1:
					if login, ok := authSnippets[c.tokens[1]]; ok {
						sc.protect(login)
					}
				case d == "reverse_proxy":
					if sc.upstream == "" {
						sc.upstream = firstUpstream(c.tokens)
					}
				case strings.HasPrefix(d, "@"):
					name := d[1:]
					if len(c.tokens) > 2 && c.tokens[1] == "host" {
						matchers[name] = append(matchers[name], c.tokens[2:]...)
					}
					for _, m := range c.children {
						if len(m.tokens) > 1 && m.tokens[0] == "host" {
							matchers[name] = append(matchers[name], m.tokens[1:]...)
						}
					}
				case (d == "handle" || d == "route" || d == "handle_path") && len(c.tokens) > 1 && strings.HasPrefix(c.tokens[1], "@"):
					name := c.tokens[1][1:]
					s := scopes[name]
					if s == nil {
						s = &cfScope{}
						scopes[name] = s
						order = append(order, name)
					}
					walk(c.children, s)
				default:
					walk(c.children, sc)
				}
			}
		}
		walk(n.children, &root)
		for _, a := range addrs {
			host, scheme := splitCaddyAddress(a)
			if len(scopes) == 0 || root.upstream != "" {
				add(host, scheme, root)
			}
		}
		for _, name := range order {
			scheme := "https"
			if len(addrs) > 0 {
				_, scheme = splitCaddyAddress(addrs[0])
			}
			for _, h := range matchers[name] {
				s := *scopes[name]
				s.protected = s.protected || root.protected
				s.login = cmp.Or(s.login, root.login)
				add(h, scheme, s)
			}
		}
	}
	return out
}

func splitCaddyAddress(a string) (host, scheme string) {
	scheme = "https"
	switch {
	case strings.HasPrefix(a, "http://"):
		scheme, a = "http", strings.TrimPrefix(a, "http://")
	case strings.HasPrefix(a, "https://"):
		a = strings.TrimPrefix(a, "https://")
	}
	if i := strings.IndexByte(a, '/'); i >= 0 {
		a = a[:i]
	}
	if h, p, err := net.SplitHostPort(a); err == nil {
		if p == "80" {
			scheme = "http"
		}
		if p != "80" && p != "443" && h != "" {
			return h + ":" + p, scheme
		}
		a = h
	}
	return a, scheme
}

// UpstreamURL turns a reverse_proxy target into a URL Farranest can check directly.
func UpstreamURL(up string) string {
	switch {
	case up == "" || strings.HasPrefix(up, "unix/") || strings.Contains(up, "{"):
		return ""
	case strings.HasPrefix(up, "http://") || strings.HasPrefix(up, "https://"):
		return up
	case strings.HasPrefix(up, "h2c://"):
		return "http://" + strings.TrimPrefix(up, "h2c://")
	case strings.HasPrefix(up, ":"):
		return "http://localhost" + up
	}
	return "http://" + up
}

// caddyfile reads a Caddyfile mounted read-only into the container.
type caddyfile struct {
	path     string
	readFile func(string) ([]byte, error)
}

func (c caddyfile) Routes(context.Context) ([]Route, error) {
	b, err := c.readFile(c.path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s (is it mounted read-only?): %w", c.path, err)
	}
	return ParseCaddyfile(string(b)), nil
}
