package redact

import (
	"regexp"
	"strings"
)

var (
	// Any name with a value after it: secretKey decides, by the wide list.
	wide = rule{
		re: regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.-]*)(` + assign + `)`),
		name: func(s string, m []int) (ending, bool) {
			sep := s[m[4]:m[5]]
			if !secretKey.MatchString(s[m[2]:m[3]]) {
				return 0, false
			}
			if quotedAssignment(s, m) {
				return atLine, true
			}
			// «authelia:4.38» is an image, not a name and its value.
			bare := m[1] < len(s) && strings.IndexByte(`"'[{\`, s[m[1]]) < 0
			return bareEnd(sep), !bare || bareEnd(sep) == atComma || strings.Contains(sep, "=") || strings.HasSuffix(sep, " ")
		},
		keep: func(name, _, v string) bool { return v == Masked || plain(name, v) },
	}
	// The variables of a command line, by the same list.
	shellVar = rule{
		re: regexp.MustCompile(`([A-Z][A-Z0-9_]{2,})(=)`),
		name: func(s string, m []int) (ending, bool) {
			if quotedAssignment(s, m) {
				return atLine, secretKey.MatchString(s[m[2]:m[3]])
			}
			return atSpace, secretKey.MatchString(s[m[2]:m[3]])
		},
		keep: func(name, _, v string) bool { return v == Masked || plain(name, v) || name == "PWD" && v[0] == '/' },
	}
	// requirepass x, auth-token x: name and value apart by spaces (redis, nginx, openvpn).
	directive = regexp.MustCompile(`(?i)^(\s*` + narrowKey + `|\s*masterauth)(\s+)([^\s=:].*)$`)
	nginxPass = regexp.MustCompile(`(?:proxy|fastcgi|uwsgi|scgi|grpc|memcached)_pass$`) // where to, not a password
	// tls { dns cloudflare TOKEN }
	caddyDNS = regexp.MustCompile(`^(\s*(?:acme_)?dns\s+[a-z][a-z0-9_]*\s+)([^\s{].*|\{.+)$`)
	caddyEnv = regexp.MustCompile(`^\{(?:env\.|\$)[A-Za-z0-9_]+\}$`)
	comment  = regexp.MustCompile(`^(\s*(?:#|//|;)+\s?)(.*)$`)

	// A line that starts with a name: «name: value», «- name = value».
	keyLine     = regexp.MustCompile(`^(\s*(?:-\s+)*)["']?([A-Za-z0-9_][A-Za-z0-9_./-]*)["']?\s*[:=]\s*(.*)$`)
	composeFile = regexp.MustCompile(`(?m)^services:\s*$`)
	// What the «secrets:» of a compose file say: their names and where they are.
	secretDef  = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+):\s*$`)
	secretFrom = regexp.MustCompile(`^\s*(?:file:\s+["']?(?:\.{0,2}|~)/[A-Za-z0-9_./-]+["']?|external:\s+(?:true|false))\s*$`)
	secretUse  = regexp.MustCompile(`^\s*(?:-\s+)?(?:(?:source:\s+)?["']?([A-Za-z0-9_.-]+)["']?|target:\s+["']?/[A-Za-z0-9_./-]+["']?|mode:\s+["']?0[0-7]{3}["']?)\s*$`)
	noValue    = regexp.MustCompile(`^(?:[&!]\S+\s*)*(?:#.*)?$`)
	item       = regexp.MustCompile(`^(\s*(?:-\s+)?)(["']?)(.*?)(["']?\s*,?\s*)$`)

	// {name: DB_PASSWORD, value: x}, on one line or on several.
	pairName  = regexp.MustCompile(`(?i)(?:^|[\s{,\["'-])(?:name|key|id|variable)["']?\s*[:=]\s*["']?([A-Za-z_][A-Za-z0-9_.-]*)`)
	pairValue = regexp.MustCompile(`(?i)(?:^|[\s{,\["'-])(value|default)(["']?\s*[:=]\s*)`)
)

// quotedAssignment is "NAME=value with spaces": the quotes hold only it.
func quotedAssignment(s string, m []int) bool {
	return s[m[4]:m[5]] == "=" && m[2] > 0 && (s[m[2]-1] == '"' || s[m[2]-1] == '\'')
}

func indent(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }

// Config hides the secrets of a configuration file, whatever its format: YAML
// (compose included), JSON, TOML, INI, XML or «name value» lines. It goes line
// by line, without a parser of each format, and would rather hide too much.
func Config(s string) string {
	c := config{col: -1, service: -1, secrets: -1, declared: declaredSecrets(s)}
	c.lines = strings.Split(xmlValues(s), "\n")
	for i, l := range c.lines {
		t := strings.TrimSuffix(l, "\r")
		c.lines[i] = c.line(i, t) + l[len(t):]
	}
	return strings.Join(c.lines, "\n")
}

type config struct {
	lines     []string
	pem       bool
	rest      *unclosed       // a value in quotes or brackets that goes on
	cont      bool            // a value that goes on after a \
	col       int             // column of the secret name whose lines below are hidden, or -1
	list      bool            // its list may start in the same column
	commented bool            // the name was in a comment
	top       string          // the name in the first column
	declared  map[string]bool // the secrets a compose file defines; nil in any other file
	secrets   int             // column of its «secrets:», which only names them, or -1
	under     int             // column of a line hidden in it, with all below, or -1
	service   int             // column of the names of a compose file's services

	prog string // client whose arguments are the lines below
	arg  bool   // the next one is its password

	named     bool // «name: DB_PASSWORD» was read: its «value:» is secret
	namedCol  int
	lastValue int    // line of the last «value:»
	masked    string // and how it looks hidden
}

func (c *config) line(i int, l string) string {
	if c.pem {
		c.pem = !pemEnd.MatchString(l)
		return Masked
	}
	if pemBegin.MatchString(l) && !pemEnd.MatchString(l) {
		c.pem = true
		return Masked
	}
	mark, body := "", l
	if m := comment.FindStringSubmatch(l); m != nil {
		mark, body = m[1], m[2]
	}
	plain := strings.Repeat(" ", len(mark)) + body
	if strings.TrimSpace(plain) == "" {
		return l
	}
	n := indent(plain)
	hidden := l[:n] + Masked
	if c.rest != nil {
		if _, _, closed := c.rest.scan(plain, 0, &quotes{}); closed {
			c.rest = nil
		}
		return hidden
	}
	goesOn := strings.HasSuffix(strings.TrimRight(plain, " \t"), `\`)
	if c.cont {
		c.cont = goesOn
		return hidden
	}
	if c.secrets >= 0 {
		if n > c.secrets || c.secrets > 0 && n == c.secrets && plain[n] == '-' {
			if c.ofSecrets(plain, n) {
				return l
			}
			return hidden
		}
		if mark == "" {
			c.secrets = -1
		}
	}
	if c.col >= 0 {
		if n > c.col || c.list && n == c.col && strings.HasPrefix(plain[n:], "-") {
			return hidden
		}
		if mark == "" || c.commented {
			c.col = -1
		}
	}

	k := keyLine.FindStringSubmatch(plain)
	if strings.HasPrefix(plain[n:], "-") || plain[n] == '}' || k != nil && len(k[1]) < c.namedCol {
		c.named = false
	}
	found := c.pairNames(plain, k)
	if found && c.lastValue == i-1 && i > 0 && c.masked != "" {
		c.lines[i-1] = c.masked
	}
	if k != nil {
		name, col := k[2], len(k[1])
		value := strings.EqualFold(name, "value")
		if value && c.named && !noValue.MatchString(k[3]) {
			c.open(col, false, mark != "", goesOn)
			_, c.rest = c.scanValue(plain, len(plain)-len(k[3]))
			return l[:len(l)-len(k[3])] + Masked
		}
		if value {
			c.lastValue, c.masked = i, l[:len(l)-len(k[3])]+Masked
		}
		if n == 0 {
			c.top, c.service = strings.ToLower(name), -1
		} else if c.top == "services" && c.service < 0 {
			c.service = n
		}
		if c.declared != nil && mark == "" && name == "secrets" && noValue.MatchString(k[3]) && (n == 0 || c.top == "services" && n > c.service) {
			c.secrets, c.under = n, -1
			return l
		}
		// A service of a compose file called «auth» is no secret.
		service := c.top == "services" && n == c.service && noValue.MatchString(k[3])
		if (secretKey.MatchString(name) || value && c.named) && !service {
			c.open(col, noValue.MatchString(k[3]), mark != "", goesOn)
		}
	}
	if out, ok := c.argument(l, plain); ok {
		return out
	}
	_, c.rest = wide.hideFrom(plain, 0)
	return mark + configLine(compose(c.pairs(body), true))
}

// declaredSecrets are the names under the «secrets:» of a compose file.
func declaredSecrets(s string) map[string]bool {
	if !composeFile.MatchString(s) {
		return nil
	}
	names, in, col := map[string]bool{}, false, 0
	for l := range strings.SplitSeq(s, "\n") {
		l = strings.TrimRight(l, " \t\r")
		if l == "" || strings.HasPrefix(strings.TrimLeft(l, " \t"), "#") {
			continue
		}
		n := indent(l)
		if n == 0 {
			in, col = l == "secrets:", 0
		} else if in && (col == 0 || n == col) {
			col = n
			if m := secretDef.FindStringSubmatch(l); m != nil {
				names[m[1]] = true
			}
		}
	}
	return names
}

// ofSecrets says whether a line under «secrets:» only names a secret or says
// where it is. What is below one that does not is part of its value.
func (c *config) ofSecrets(l string, n int) bool {
	if c.under >= 0 && n > c.under {
		return false
	}
	c.under = -1
	ok := false
	if c.secrets == 0 {
		m := secretDef.FindStringSubmatch(l)
		ok = m != nil && c.declared[m[1]] || secretFrom.MatchString(l)
	} else {
		m := secretUse.FindStringSubmatch(l)
		ok = m != nil && (m[1] == "" || c.declared[m[1]])
	}
	if !ok {
		c.under = n
	}
	return ok
}

func (c *config) open(col int, list, commented, goesOn bool) {
	c.col, c.list, c.commented, c.cont = col, list, commented, goesOn
}

func (c *config) scanValue(s string, i int) (int, *unclosed) {
	_, to, rest := (&quotes{}).value(s, i, atLine)
	return to, rest
}

// argument follows a command written one argument per line.
func (c *config) argument(l, plain string) (string, bool) {
	m := item.FindStringSubmatch(plain)
	if m == nil || strings.TrimSpace(m[1]) == "" && m[2] == "" && !strings.HasPrefix(m[3], "-") {
		c.prog, c.arg = "", false
		if m := client.FindAllStringSubmatch(plain, -1); m != nil {
			c.prog = m[len(m)-1][1]
		}
		return "", false
	}
	head, a := l[:len(m[1])+len(m[2])], m[3]
	if c.arg {
		c.arg = false
		return head + Masked + m[4], true
	}
	masked, next := clientArg(c.prog, a)
	c.arg = next || secretFlagArgv.MatchString(a)
	if masked != "" {
		return head + masked + m[4], true
	}
	if base := a[strings.LastIndexByte(a, '/')+1:]; base != "" && client.FindString(base) == base {
		c.prog = base
		return "", false
	}
	if out, prog := hideClientFlags(a, c.prog); out != a {
		c.prog = prog
		return head + configLine(out) + m[4], true
	}
	return "", false
}

// pairNames remembers whether the last «name: X» of a line names a secret,
// and says whether this line has one that does.
func (c *config) pairNames(l string, k []string) bool {
	found := false
	for _, m := range pairName.FindAllStringSubmatch(l, -1) {
		c.named = secretKey.MatchString(m[1])
		found = found || c.named
	}
	if found && k != nil {
		c.namedCol = len(k[1])
	}
	return found
}

// pairs hides the values of a line whose name, next to them, names a secret.
func (c *config) pairs(l string) string {
	names := pairName.FindAllStringSubmatchIndex(l, -1)
	if len(names) == 0 {
		return l
	}
	secret := func(i int) bool { return secretKey.MatchString(l[names[i][2]:names[i][3]]) }
	next := 0 // the first name after the value
	r := rule{re: pairValue, name: func(_ string, m []int) (ending, bool) {
		for next < len(names) && names[next][0] < m[0] {
			next++
		}
		if next > 0 && !strings.ContainsAny(l[min(names[next-1][3], m[2]):m[2]], "{}<>") {
			return atComma, secret(next - 1)
		}
		return atComma, next < len(names) && secret(next)
	}}
	return r.hide(l)
}

func configLine(l string) string {
	l = wide.hide(l)
	if m := caddyDNS.FindStringSubmatch(l); m != nil && !caddyEnv.MatchString(m[2]) {
		return m[1] + Masked
	}
	if m := directive.FindStringSubmatch(l); m != nil && !nginxPass.MatchString(m[1]) && !plain(m[1], m[3]) {
		return m[1] + m[2] + Masked
	}
	return Text(l)
}

var (
	xmlTag  = regexp.MustCompile(`(?s)<!\[CDATA\[|<(/?)([A-Za-z_][\w:.-]*)((?:"[^"]*"|'[^']*'|[^<>"'])*)>`)
	xmlName = regexp.MustCompile(`(?i)(?:^|\s)(?:key|name|id)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	xmlAttr = regexp.MustCompile(`(?i)((?:^|\s)value\s*=\s*)("[^"]*"|'[^']*')`)
)

// xmlValues hides the content of the elements with a secret-looking name, and
// that of <add key="Password" value="x"/> and <property name="password">x</…>.
func xmlValues(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	unclosed := map[string]bool{} // names with no closing tag after them
	var b strings.Builder
	done, until := 0, "" // until is the element being hidden
	cdata := strings.LastIndex(s, "]]>")
	for pos := 0; ; pos = done {
		m := xmlTag.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		for i := range m {
			if m[i] >= 0 {
				m[i] += pos
			}
		}
		if m[4] < 0 {
			if cdata < m[1] { // it never ends: no such thing
				m[1] = m[0] + 1
			} else {
				m[1] += strings.Index(s[m[1]:], "]]>") + 3
			}
		}
		text := s[done:m[0]]
		if until != "" {
			text = hideText(text)
		}
		b.WriteString(text)
		done = m[1]
		tag := s[m[0]:m[1]]
		if m[4] < 0 { // CDATA
			if until != "" {
				tag = hideText(tag)
			}
			b.WriteString(tag)
			continue
		}
		name, attrs := s[m[4]:m[5]], s[m[6]:m[7]]
		if m[2] < m[3] {
			if name == until {
				until = ""
			}
			b.WriteString(tag)
			continue
		}
		secret := secretKey.MatchString(name)
		if a := xmlName.FindStringSubmatch(attrs); a != nil && secretKey.MatchString(a[1]+a[2]) {
			secret = true
		}
		if secret || until != "" {
			// The lines of a value on several stay: edits go by line number.
			attrs = xmlAttr.ReplaceAllStringFunc(attrs, func(a string) string {
				return xmlAttr.FindStringSubmatch(a)[1] + `"` + Masked + strings.Repeat("\n", strings.Count(a, "\n")) + `"`
			})
		}
		b.WriteString(s[m[0]:m[6]] + attrs + ">")
		if secret && until == "" && !strings.HasSuffix(attrs, "/") && !unclosed[name] {
			if strings.Contains(s[done:], "</"+name) {
				until = name
			} else {
				unclosed[name] = true
			}
		}
	}
	b.WriteString(s[done:])
	return b.String()
}

func hideText(s string) string {
	return maskLines(s, func(l string) string {
		if strings.TrimSpace(l) == "" {
			return l
		}
		return l[:indent(l)] + Masked
	})
}

var (
	unitEnv  = regexp.MustCompile(`^[\s#;]*Environment\s*=`)
	unitCred = regexp.MustCompile(`^(\s*SetCredential(?:Encrypted)?\s*=\s*[^:\s]+:)(.+)$`)
)

// Unit hides the secrets of a systemd unit file: what its Environment= lines
// give to secret-looking names, its credentials and what Text recognises.
func Unit(s string) string {
	cred := false
	s = maskLines(s, func(l string) string {
		more := strings.HasSuffix(strings.TrimRight(l, " \t\r"), `\`)
		if cred {
			cred = more
			return Masked
		}
		if m := unitCred.FindStringSubmatch(l); m != nil {
			cred = more
			return m[1] + Masked
		}
		return l
	})
	var b strings.Builder
	for s != "" {
		end := logicalLine(s)
		l := s[:end]
		s = s[end:]
		if head := unitEnv.FindString(l); head != "" {
			b.WriteString(head)
			l = unitVars(l[len(head):])
		}
		b.WriteString(l)
	}
	return Text(shellVar.hide(b.String()))
}

// logicalLine is the length of the first line with those it goes on in.
func logicalLine(s string) int {
	for i := 0; ; {
		n := strings.IndexByte(s[i:], '\n')
		if n < 0 {
			return len(s)
		}
		i += n + 1
		if !strings.HasSuffix(strings.TrimRight(s[:i], "\r\n"), `\`) {
			return i
		}
	}
}

// unitVars hides the secrets of a list of assignments, split as systemd does:
// at the spaces outside quotes, with \ before what counts as itself.
func unitVars(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		start, q := i, byte(0)
		for ; i < len(s); i++ {
			c := s[i]
			if c == '\\' && i+1 < len(s) {
				if q == 0 && (s[i+1] == '\n' || s[i+1] == '\r') {
					break
				}
				i++
			} else if q != 0 {
				if c == q {
					q = 0
				}
			} else if c == '"' || c == '\'' {
				q = c
			} else if strings.IndexByte(" \t\r\n", c) >= 0 {
				break
			}
		}
		word := s[start:i]
		open := word[:len(word)-len(strings.TrimLeft(word, `"'`))]
		if name, v, ok := strings.Cut(word[len(open):], "="); ok && strings.Trim(v, `"'`) != "" && secretKey.MatchString(name) && !plain(name, v) {
			word = open + name + "=" + Masked + open
		}
		b.WriteString(word)
		for i < len(s) && (strings.IndexByte(" \t\r\n", s[i]) >= 0 || s[i] == '\\' && i+1 < len(s) && (s[i+1] == '\n' || s[i+1] == '\r')) {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}
