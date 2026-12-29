package proxy

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/farravid/farranest/internal/catalog"
)

type cfNode struct {
	tokens   []string
	children []*cfNode
	block    bool // its line had a "{"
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
	var pending []string // addresses that go on in the next line
	for _, toks := range lines {
		toks = append(pending, toks...)
		pending = nil
		if len(stack) == 1 && strings.HasSuffix(toks[len(toks)-1], ",") {
			pending = toks
			continue
		}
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
		block := slices.Contains(toks, "{")
		opens := toks[len(toks)-1] == "{"
		if opens {
			toks = toks[:len(toks)-1]
		}
		closes := len(toks) > 0 && toks[len(toks)-1] == "}"
		if closes {
			toks = toks[:len(toks)-1]
		}
		n := &cfNode{tokens: toks, block: block}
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

// isAuth: directives that stop a visitor who has not signed in.
func isAuth(d string) bool {
	return d == "forward_auth" || d == "basic_auth" || d == "basicauth"
}

// splitMatcher separates a directive's matcher ("/admin*", "@name", "*"), if
// it has one, from its arguments.
func splitMatcher(toks []string) (matcher string, args []string) {
	if len(toks) > 1 && (toks[1] == "*" || strings.HasPrefix(toks[1], "/") || strings.HasPrefix(toks[1], "@")) {
		return toks[1], toks[2:]
	}
	return "", toks[1:]
}

// caddyLogin names the service a forward_auth directive asks, from its
// upstream (on its line or in `to`) and its uri.
func caddyLogin(n *cfNode) string {
	if n.tokens[0] != "forward_auth" {
		return ""
	}
	_, args := splitMatcher(n.tokens)
	target := strings.Join(args, " ")
	for _, c := range n.children {
		if len(c.tokens) > 1 && (c.tokens[0] == "uri" || c.tokens[0] == "to") {
			target += " " + strings.Join(c.tokens[1:], " ")
		}
	}
	return catalog.Login(target)
}

// firstUpstream is the first destination of a reverse_proxy, on its line or in
// its block's `to`.
func firstUpstream(n *cfNode) string {
	args := n.tokens[1:]
	for _, c := range n.children {
		if len(c.tokens) > 0 && c.tokens[0] == "to" {
			args = append(slices.Clip(args), c.tokens[1:]...)
		}
	}
	for _, t := range args {
		if strings.HasPrefix(t, "@") || strings.HasPrefix(t, "/") || t == "*" || strings.HasPrefix(t, "{") {
			continue
		}
		return t
	}
	return ""
}

// cfSnippets are the reusable blocks, "(name)" and "&(name)", by name.
type cfSnippets map[string][]*cfNode

func snippetName(toks []string) (string, bool) {
	if len(toks) != 1 || !strings.HasPrefix(strings.TrimPrefix(toks[0], "&"), "(") {
		return "", false
	}
	return strings.Trim(toks[0], "&()"), true
}

// expand writes the snippets in place of their imports. The import of a file
// stays as it is: only the mounted Caddyfile is read.
func (s cfSnippets) expand(nodes []*cfNode, args []string, depth int) []*cfNode {
	var pairs []string
	for i, a := range args {
		pairs = append(pairs, fmt.Sprintf("{args[%d]}", i), a, fmt.Sprintf("{args.%d}", i), a)
	}
	rep := strings.NewReplacer(pairs...)
	var out []*cfNode
	for _, n := range nodes {
		toks := make([]string, len(n.tokens))
		for i, t := range n.tokens {
			toks[i] = rep.Replace(t)
		}
		if len(toks) > 1 && (toks[0] == "import" || toks[0] == "invoke") && depth < 8 {
			if body, ok := s[strings.Trim(toks[1], "&()")]; ok {
				out = append(out, s.expand(body, toks[2:], depth+1)...)
				continue
			}
		}
		c := *n
		c.tokens = toks
		c.children = s.expand(n.children, args, depth)
		out = append(out, &c)
	}
	return out
}

// cfSite reads what one site block does with the front page of a host.
type cfSite struct {
	matchers map[string][]*cfNode // "@name" -> its conditions
}

// collect gathers the named matchers, and the hosts that some block serves
// through one, in order.
func (s *cfSite) collect(nodes []*cfNode) (hosts []string) {
	var blocks []string
	var walk func([]*cfNode)
	walk = func(nodes []*cfNode) {
		for _, n := range nodes {
			if len(n.tokens) == 0 {
				continue
			}
			if d := n.tokens[0]; strings.HasPrefix(d, "@") {
				if len(n.tokens) > 1 {
					s.matchers[d] = append(s.matchers[d], &cfNode{tokens: n.tokens[1:], children: n.children})
				} else {
					s.matchers[d] = append(s.matchers[d], n.children...)
				}
				continue
			}
			if m, _ := splitMatcher(n.tokens); isBlock(n.tokens[0]) && strings.HasPrefix(m, "@") {
				blocks = append(blocks, m)
			}
			walk(n.children)
		}
	}
	walk(nodes)
	for _, m := range blocks {
		for _, c := range s.matchers[m] {
			if len(c.tokens) > 1 && c.tokens[0] == "host" {
				hosts = append(hosts, c.tokens[1:]...)
			}
		}
	}
	return hosts
}

func isBlock(d string) bool { return d == "handle" || d == "handle_path" || d == "route" }

// front: whether a matcher lets the front page of host through.
func (s *cfSite) front(matcher, host string) tri {
	switch {
	case matcher == "":
		return yes
	case strings.HasPrefix(matcher, "@"):
		conds, ok := s.matchers[matcher]
		if !ok {
			return maybe
		}
		return allConds(conds, host)
	}
	return anyPath([]string{matcher})
}

// allConds: every kind of condition has to hold; lines of the same kind add up.
func allConds(conds []*cfNode, host string) tri {
	var paths, hosts []string
	out := yes
	for _, c := range conds {
		if len(c.tokens) == 0 {
			continue
		}
		switch args := c.tokens[1:]; c.tokens[0] {
		case "host":
			hosts = append(hosts, args...)
		case "path":
			paths = append(paths, args...)
		case "not":
			inner := c.children
			if len(args) > 0 {
				inner = []*cfNode{{tokens: args}}
			}
			out = min(out, yes-allConds(inner, host))
		default:
			out = min(out, maybe) // an address, a header, an expression…
		}
	}
	if len(paths) > 0 {
		out = min(out, anyPath(paths))
	}
	if len(hosts) > 0 {
		hit := no
		for _, h := range hosts {
			_, parent, _ := strings.Cut(host, ".")
			if strings.EqualFold(h, host) || h == "*."+parent {
				hit = yes
			} else if strings.Contains(h, "{") {
				hit = max(hit, maybe)
			}
		}
		out = min(out, hit)
	}
	return out
}

func anyPath(patterns []string) tri {
	out := no
	for _, p := range patterns {
		switch {
		case p == "*" || p == "/" || p == "/*":
			return yes
		case strings.Contains(p, "{"):
			out = maybe
		}
	}
	return out
}

// cfFront is what happens to a visitor who opens the front page of a host.
type cfFront struct {
	upstream  string // who serves it, "" if it is not a reverse proxy
	elsewhere string // first upstream of other paths, or of some visitors
	path      bool   // elsewhere is of other paths
	served    bool   // something answers: a proxy, files, a redirect
	protected bool
	login     string
}

// caddyRank puts directives in the order Caddy runs them, which is not the one
// they are written in. Matched blocks go before the ones that take the rest.
// https://caddyserver.com/docs/caddyfile/directives#directive-order
func caddyRank(n *cfNode) int {
	m, _ := splitMatcher(n.tokens)
	rank := map[string]int{"redir": 0, "basic_auth": 1, "basicauth": 1, "forward_auth": 1, "handle": 2, "handle_path": 2, "route": 4}
	r, ok := rank[n.tokens[0]]
	switch {
	case !ok:
		return 6
	case r >= 2 && m == "":
		return r + 1
	}
	return r
}

// serve follows the front page of host through nodes. asWritten: inside a
// route, directives run in the order they are written in.
func (s *cfSite) serve(nodes []*cfNode, host string, asWritten bool) cfFront {
	nodes = slices.DeleteFunc(slices.Clone(nodes), func(n *cfNode) bool { return len(n.tokens) == 0 })
	if !asWritten {
		slices.SortStableFunc(nodes, func(a, b *cfNode) int { return caddyRank(a) - caddyRank(b) })
	}
	var out cfFront
	handled := false // of several handles, only the first that matches runs
	open := false    // some visitors may take another way in, without signing in
	for _, n := range nodes {
		d := n.tokens[0]
		m, _ := splitMatcher(n.tokens)
		hit := s.front(m, host)
		switch {
		case isAuth(d):
			if hit == yes && !out.served {
				out.protected = true
				out.login = cmp.Or(out.login, caddyLogin(n))
			}
		case isBlock(d):
			b := s.serve(n.children, host, d == "route")
			if out.elsewhere == "" {
				out.elsewhere = cmp.Or(b.upstream, b.elsewhere)
				out.path = hit == no || b.upstream == "" && b.path
			}
			exclusive := d != "route"
			if out.served || hit == no || exclusive && handled {
				continue
			}
			if hit == maybe {
				open = open || !b.protected
				continue
			}
			handled = handled || exclusive
			out.served, out.upstream = b.served, b.upstream
			out.protected = out.protected || b.protected && !open
			out.login = cmp.Or(out.login, b.login)
		case d == "reverse_proxy":
			up := firstUpstream(n)
			if out.elsewhere == "" {
				out.elsewhere, out.path = up, hit == no
			}
			if hit == yes && !out.served {
				out.served, out.upstream = true, up
			}
		case d == "redir" || d == "respond" || d == "file_server" || d == "php_fastcgi" || d == "abort" || d == "error":
			// A redirect of the front page runs before the sign-in, but where
			// it sends the visitor is not known to be behind one or not.
			if d == "redir" && !asWritten {
				continue
			}
			out.served = out.served || hit == yes
		}
	}
	if !out.protected {
		out.login = ""
	}
	return out
}

// caddySites turns one site block into routes, for the best one per host to
// be picked. body has its snippets expanded.
func caddySites(addrs []string, body []*cfNode, container string) []hostRoute {
	s := &cfSite{matchers: map[string][]*cfNode{}}
	named := s.collect(body)
	var out []hostRoute
	add := func(host, scheme string, wholeSite, always bool) {
		if host == "" || strings.ContainsAny(host, "*{") {
			return
		}
		name := host
		if h, _, err := net.SplitHostPort(host); err == nil {
			name = h
		}
		name = strings.Trim(name, "[]")
		f := s.serve(body, name, false)
		rt := Route{Host: host, Scheme: scheme, Upstream: cmp.Or(f.upstream, f.elsewhere), Container: container}
		rt.PathOnly = rt.Upstream != "" && (!wholeSite || f.upstream == "" && f.path)
		if !always && rt.Upstream == "" {
			return
		}
		if wholeSite {
			rt.Protected, rt.Login = f.protected, f.login
		}
		rank := 0
		if rt.Upstream != "" {
			rank += 2
		}
		if wholeSite && f.upstream != "" {
			rank += 4
		}
		if scheme == "https" {
			rank++
		}
		out = append(out, hostRoute{Route: rt, front: yes, rank: rank})
	}
	for _, a := range addrs {
		host, scheme := splitCaddyAddress(a)
		_, path, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "http://"), "https://"), "/")
		add(host, scheme, path == "" || path == "*", len(named) == 0)
	}
	scheme := "https"
	if len(addrs) > 0 {
		_, scheme = splitCaddyAddress(addrs[0])
	}
	for _, h := range named {
		if !slices.ContainsFunc(out, func(r hostRoute) bool { return r.Host == h }) {
			add(h, scheme, true, true)
		}
	}
	return out
}

// ParseCaddyfile lists the hosts a Caddyfile serves, with their upstream and
// whether a sign-in guards their front page. Global options and imports of
// other files are skipped; imports of local snippets are followed.
func ParseCaddyfile(src string) []Route {
	top := parseCaddyTree(src)
	// A single site may leave its braces out: the other lines are its body.
	if len(top) > 0 && !top[0].block && top[0].tokens[0] != "import" {
		top[0].children, top = top[1:], top[:1]
	}
	snippets := cfSnippets{}
	for _, n := range top {
		if name, ok := snippetName(n.tokens); ok {
			snippets[name] = n.children
		}
	}
	var out []hostRoute
	for _, n := range top {
		if _, ok := snippetName(n.tokens); ok || len(n.tokens) == 0 || n.tokens[0] == "import" {
			continue // global options, snippet or file import
		}
		out = append(out, caddySites(caddyAddresses(strings.Join(n.tokens, " ")), snippets.expand(n.children, nil, 0), "")...)
	}
	return pickRoutes(out)
}

// caddyAddresses splits "a.com, b.com" or "a.com b.com".
func caddyAddresses(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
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
		if strings.Contains(h, ":") {
			h = "[" + h + "]"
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
