package redact

import (
	"regexp"
	"slices"
	"strings"
)

// A password also goes in plain sight as the argument of a program with no
// flag that names it (htpasswd -b FILE sam PW), or in the echo that feeds one
// that reads it from its input (echo PW | sudo -S reboot).

type span struct{ from, to int }

// shell reads the words of a command from i on. It starts at any point, also
// inside a text in quotes or a log line, so a quote that nothing closes on its
// line, or that closes one opened before, ends the command.
type shell struct {
	s string
	i int
	// prose: «`useradd -p` or `openssl passwd`» names two commands.
	prose bool
}

// near is how far from its program a password is looked for, and maxWords in
// how many words: a log can be one line of megabytes.
const (
	near     = 2 << 10
	maxWords = 50
)

func shellAt(s string, i int) shell { return shell{s: s[:min(len(s), i+near)], i: i} }

// oneLine joins the lines of a command that end in \, each byte in its place.
func oneLine(s string) string { return strings.ReplaceAll(s, "\\\n", "  ") }

const ends = "|;&\n()<>"

var nextCode = regexp.MustCompile("^`(?:,|,? (?:or|and)) `")

// word is the next word of the command; false at its end, with i on what ends it.
func (p *shell) word() (span, bool) {
	s := p.s
	for p.i < len(s) && (s[p.i] == ' ' || s[p.i] == '\t') {
		p.i++
	}
	from := p.i
	for p.i < len(s) {
		switch c := s[p.i]; {
		case c == ' ' || c == '\t' || strings.IndexByte(ends, c) >= 0:
			if (c == '<' || c == '>') && strings.Trim(s[from:p.i], "0123456789") == "" {
				return span{from, p.i}, false // the 2 of 2>/dev/null
			}
			return span{from, p.i}, p.i > from
		case c == '\\':
			p.i = min(p.i+2, len(s))
		case c == '"' || c == '\'':
			n := closing(s[p.i+1:], c)
			after := p.i + 1
			stuck := p.i > 0 && strings.IndexByte(" \t=(", s[p.i-1]) < 0
			if n < 0 || stuck && (after == len(s) || strings.IndexByte(" \t,}])\n;&|", s[after]) >= 0) {
				return span{from, p.i}, p.i > from
			}
			p.i = after + n + 1
		case strings.HasPrefix(s[p.i:], "$("):
			n := substitution(s[p.i:])
			if n < 0 {
				return span{from, p.i}, p.i > from
			}
			p.i += n
		case c == '`':
			n := closing(s[p.i+1:], c)
			if n < 0 || p.prose && nextCode.MatchString(s[p.i:]) {
				return span{from, p.i}, p.i > from
			}
			p.i += n + 2
		default:
			p.i++
		}
	}
	return span{from, p.i}, p.i > from
}

// words are the ones up to the end of the command.
func (p *shell) words() (out []span) {
	for len(out) < maxWords {
		w, ok := p.word()
		if !ok {
			break
		}
		out = append(out, w)
	}
	return out
}

// closing is where the quote opened just before s ends, on the same line; -1
// if it does not.
func closing(s string, quote byte) int {
	for i := 0; i < len(s) && s[i] != '\n'; i++ {
		switch {
		case s[i] == quote:
			return i
		case s[i] == '\\' && quote != '\'':
			i++
		case quote == '"' && strings.HasPrefix(s[i:], "$("):
			n := substitution(s[i:])
			if n < 0 {
				return -1
			}
			i += n - 1
		}
	}
	return -1
}

// substitution is the length of the $(…) s starts with; -1 if nothing closes it
// on its line.
func substitution(s string) int {
	depth := 0
	for i := 1; i < len(s) && s[i] != '\n'; i++ {
		switch s[i] {
		case '\\':
			i++
		case '\'':
			if n := closing(s[i+1:], '\''); n >= 0 {
				i += n + 1
			}
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

const (
	varName = `\$(?:\w+|\{\w+\})`
	command = "\\$\\((?:[^()]|\\([^()]*\\))*\\)|`[^`]*`"
)

var (
	// computed is a text with nothing of its own but a user's name.
	computed  = regexp.MustCompile(`^(?:(?:[\w.-]*:)?(?:` + varName + `|` + command + `|%s|\\[nr]))*$`)
	variables = regexp.MustCompile(varName)
	printed   = regexp.MustCompile(`^(?:\$\(|` + "`" + `)[ \t]*(?:echo|printf)[ \t]`)
	// answers are what a program is told that is no password: yes to a
	// question, or the mark of an account without one.
	answers = regexp.MustCompile(`^(?i:y|yes|n|no|[!*x]{1,2})(?:\\n)?$`)
	unquote = strings.NewReplacer(`\$`, "\x00", `"`, "")
	noVars  = strings.NewReplacer(`$`, "\x00", "`", "\x00")
	// $'…' is a text, not a variable, and $A"b" is not the variable Ab.
	dollarQuote = regexp.MustCompile(`\$(["'])`)
	stuckQuote  = regexp.MustCompile(`(\w["'])(\w)`)
)

// literal is the part of a word, or of the variable it takes, that carries
// its value in plain sight.
func literal(s string, w span) (span, bool) {
	raw := s[w.from:w.to]
	if strings.Contains(raw, Masked) {
		return w, false
	}
	raw = stuckQuote.ReplaceAllString(dollarQuote.ReplaceAllString(raw, "$1"), "$1\x00$2")
	var text strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\'' {
			if n := closing(raw[i+1:], '\''); n >= 0 && strings.Count(raw[:i], `"`)%2 == 0 {
				text.WriteString(noVars.Replace(raw[i+1 : i+1+n]))
				i += n + 1
				continue
			}
		}
		if raw[i] == '\\' && i+1 < len(raw) {
			text.WriteString(unquote.Replace(raw[i : i+2]))
			i++
			continue
		}
		if raw[i] != '"' {
			text.WriteByte(raw[i])
		}
	}
	t := strings.TrimSpace(text.String())
	if answers.MatchString(t) {
		return w, false
	}
	if !computed.MatchString(t) {
		return w, true
	}
	if printed.MatchString(t) {
		p := shell{s: strings.TrimRight(strings.TrimLeft(t, "$(`"), ")`")}
		for _, x := range p.words()[1:] {
			if _, ok := literal(p.s, x); ok && p.s[x.from] != '-' {
				return w, true
			}
		}
	}
	vars := variables.FindAllString(t, -1)
	slices.Sort(vars)
	for _, v := range slices.Compact(vars) {
		set := strings.Trim(v, "${}") + "="
		start := max(0, w.from-near)
		for before := s[start:w.from]; ; {
			at := strings.LastIndex(before, set)
			if at < 0 {
				break
			}
			from := start + at + len(set)
			before = before[:at]
			if at > 0 && strings.IndexByte(" \t\n;&(\"'", before[at-1]) < 0 {
				continue
			}
			p := shellAt(s, from)
			if x, ok := p.word(); ok && x.from == from && !variables.MatchString(s[x.from:x.to]) {
				if x, ok := literal(s, x); ok {
					return x, true
				}
			}
		}
	}
	return w, false
}

var (
	takesArgument = regexp.MustCompile(`(?:^|[^\w.-])(htpasswd|openssl[ \t]+passwd|pihole|useradd|usermod|mysqladmin|mariadb-admin|reset-admin-password|mkpasswd|(?:docker|podman|nerdctl|buildah|skopeo)[ \t]+login)\b`)
	shortPassword = regexp.MustCompile(`^-[aDlLmMNorU]*p`)
	// valued are the flags of those programs whose value is the next word.
	valued = map[string][]string{
		"htpasswd":             {"-C", "-r"},
		"mkpasswd":             {"-m", "-S", "-R", "-P"},
		"openssl":              {"-salt", "-in", "-rand", "-writerand", "-provider", "-provider-path", "-propquery"},
		"reset-admin-password": {"--homepath", "--config", "--configOverrides", "--pluginsDir", "--user-id"},
	}
)

// argPasswords are the passwords among the arguments of a program. In prose
// («openssl passwd failed») only what reads as a command counts.
func argPasswords(s string, prose bool) (out []span) {
	s = oneLine(s)
	for _, m := range takesArgument.FindAllStringSubmatchIndex(s, -1) {
		if m[3] == len(s) || s[m[3]] != ' ' && s[m[3]] != '\t' {
			continue
		}
		prog, _, _ := strings.Cut(strings.ReplaceAll(s[m[2]:m[3]], "\t", " "), " ")
		p := shellAt(s, m[3])
		p.prose = prose
		ws := p.words()
		var flags, args, found []span
		for i := 0; i < len(ws); i++ {
			w := s[ws[i].from:ws[i].to]
			if w[0] != '-' || w == "-" {
				args = append(args, ws[i])
				continue
			}
			flags = append(flags, ws[i])
			switch {
			case slices.Contains(valued[prog], w):
				i++
			case prog == "useradd" || prog == "usermod" || strings.HasSuffix(s[m[2]:m[3]], "login"):
				if n := len(shortPassword.FindString(w)); n == len(w) && i+1 < len(ws) {
					i++
					found = append(found, ws[i])
				} else if n > 0 && n < len(w) {
					found = append(found, span{ws[i].from + n, ws[i].to})
				}
			}
		}
		has := func(letter string) bool {
			return slices.ContainsFunc(flags, func(f span) bool {
				w := s[f.from:f.to]
				return w[1] != '-' && strings.Contains(w, letter)
			})
		}
		switch prog {
		case "htpasswd":
			at := 2 // FILE sam PW
			if has("n") {
				at = 1
			}
			if has("b") && len(args) > at && (!prose || len(args) == at+1) {
				found = args[at:]
			}
		case "openssl", "mkpasswd":
			if !prose || len(flags) > 0 {
				found = args
			}
		case "reset-admin-password":
			if !prose || len(args) == 1 {
				found = args
			}
		case "pihole":
			if len(ws) == 0 {
				continue
			}
			after := 0 // setpassword PW, or -a -p PW
			if s[ws[0].from:ws[0].to] == "setpassword" {
				after = 1
			} else if len(ws) > 1 && s[ws[0].from:ws[0].to] == "-a" && s[ws[1].from:ws[1].to] == "-p" {
				after = 2
			}
			if after > 0 && (!prose || len(ws) == after+1) {
				found = ws[after:]
			}
		case "mysqladmin", "mariadb-admin":
			for i, a := range args[:max(0, len(args)-1)] {
				if w := s[a.from:a.to]; (w == "password" || w == "old-password") && (!prose || len(flags) > 0) {
					found = args[i+1 : i+2]
					break
				}
			}
		}
		if prose && slices.ContainsFunc(append(args, found...), func(w span) bool {
			return s[w.from:w.to] != Masked && state.MatchString(s[w.from:w.to])
		}) {
			continue
		}
		for _, w := range found {
			if x, ok := literal(s, w); ok {
				out = append(out, x)
			}
		}
	}
	return out
}

var (
	prints      = regexp.MustCompile(`(?:^|[^\w./-]|/bin/)(?:echo|printf|yes)[ \t]`)
	stdinFlag   = regexp.MustCompile(`^--pass[a-z-]*-stdin$`)
	opensVolume = regexp.MustCompile(`^(?:open|create|resize|reencrypt|luks\w+|\w+Open)$`)
	sudoValued  = regexp.MustCompile(`^(?:-[A-Za-z]*[CDghpRrtTuU]|--(?:chdir|chroot|close-from|group|host|other-user|prompt|role|type|user))$`)
	hereDoc     = regexp.MustCompile(`<<-?[ \t]*(["'\\]?)(\w+)["']?[^\n]*\n`)
	fedText     = regexp.MustCompile(`<<<|<[ \t]+<\([ \t]*(?:command[ \t]+)?(?:/(?:usr/)?bin/)?(?:echo|printf|yes)[ \t]+(?:-[neE]+[ \t]+)*`)
	redirects   = strings.NewReplacer(">&", "> ", "<&", "< ", "&>", " >", ">|", "> ")
	onlyFinds   = regexp.MustCompile(`^` + looker)
)

// readsPassword tells whether a command takes a password from its input.
// chpasswd and passwd are looked for in stdin.go.
func readsPassword(s string, ws []span) bool {
	if len(ws) == 0 || onlyFinds.MatchString(s[ws[0].from:ws[len(ws)-1].to]) {
		return false
	}
	arg := make([]string, len(ws))
	for i, w := range ws {
		arg[i] = strings.Trim(s[w.from:w.to], `"'`)
	}
	flag := func(after []string, letter string) bool {
		return slices.ContainsFunc(after, func(a string) bool {
			return len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.Contains(a, letter)
		})
	}
	for i, a := range arg {
		if raw := s[ws[i].from:ws[i].to]; a != raw && strings.Contains(a, " ") { // sh -c '…', ssh nas '…'
			if some, _ := readers(a); some {
				return true
			}
		}
		rest := arg[i+1:]
		switch a[strings.LastIndexByte(a, '/')+1:] {
		case "sudo":
			for j := 0; j < len(rest) && strings.HasPrefix(rest[j], "-"); j++ {
				if rest[j] == "--stdin" || flag(rest[j:j+1], "S") {
					return true
				}
				if sudoValued.MatchString(rest[j]) {
					j++
				}
			}
		case "cryptsetup":
			if slices.ContainsFunc(rest, opensVolume.MatchString) {
				return true
			}
		case "smbpasswd":
			if flag(rest, "s") {
				return true
			}
		case "htpasswd":
			if flag(rest, "i") {
				return true
			}
		case "openssl":
			if len(rest) > 0 && rest[0] == "passwd" && slices.Contains(rest, "-stdin") {
				return true
			}
		default:
			if stdinFlag.MatchString(a) {
				return true
			}
		}
	}
	return false
}

// fedPasswords are the texts that echo or printf write to a program that takes
// a password from its input, and the ones it gets with <<< or < <(echo …).
func fedPasswords(s string) (out []span) {
	s = oneLine(s)
	add := func(ws []span) {
		for _, w := range ws {
			if x, ok := literal(s, w); ok {
				out = append(out, x)
			}
		}
	}
	for _, m := range prints.FindAllStringIndex(s, -1) {
		p := shellAt(s, m[1])
		ws := p.words()
		for len(ws) > 0 && s[ws[0].from] == '-' {
			ws = ws[1:]
		}
		if len(ws) > 0 && p.reachesReader() {
			add(ws)
		}
	}
	for _, m := range fedText.FindAllStringIndex(s, -1) {
		line := s[max(0, m[0]-near):m[0]]
		if _, last := readers(line[strings.LastIndexByte(line, '\n')+1:]); last {
			p := shellAt(s, m[1])
			ws := p.words()
			if s[m[1]-1] == '<' {
				ws = ws[:min(1, len(ws))]
			}
			add(ws)
		}
	}
	return out
}

// readers tells whether some command of a line reads a password, and whether
// the last one does.
func readers(line string) (some, last bool) {
	line = redirects.Replace(line)
	var ws []span
	for p := (shell{s: line}); ; p.i++ {
		ws = append(ws, p.words()...)
		if p.i < len(line) && strings.IndexByte("|;&\n", line[p.i]) < 0 {
			continue // a redirection or a group
		}
		last = readsPassword(line, ws)
		some = some || last
		if p.i >= len(line) {
			return some, last
		}
		ws = nil
	}
}

// reachesReader follows what a command writes, from its end, through the pipes
// and out of the group it is in, up to one that reads a password.
func (p *shell) reachesReader() bool {
	piped, depth := false, 0
	done := false  // another command follows, and only their group can be piped
	for range 30 { // a log is no command: don't follow it to its end
		if p.i >= len(p.s) {
			return false
		}
		c := p.s[p.i]
		p.i++
		next := byte(0)
		if p.i < len(p.s) {
			next = p.s[p.i]
		}
		switch {
		case c == '|' && next != '|':
			p.i += len(p.s[p.i:]) - len(strings.TrimLeft(p.s[p.i:], "& \t\r\n\\"))
			piped = piped || depth == 0 && !done
		case c == '&' && p.i > 1 && p.s[p.i-2] == '>': // 2>&1
		case c == ';' || c == '&' || c == '\n' || c == '|':
			if c == next {
				p.i++
			}
			if depth == 0 {
				piped, done = false, true
			}
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == ')':
			done = false
		}
		ws := p.words()
		for _, w := range ws {
			switch p.s[w.from:w.to] {
			case "{":
				depth++
			case "}":
				if depth == 0 {
					done = false
				}
				depth = max(0, depth-1)
			}
		}
		if piped && readsPassword(p.s, ws) {
			return true
		}
	}
	return false
}

// anyLiteral tells whether a text that goes to a program carries something of
// its own, and not only variables.
func anyLiteral(s string) bool {
	s = oneLine(s)
	p := shell{s: s}
	for p.i < len(s) {
		for _, w := range p.words() {
			if _, ok := literal(s, w); ok {
				return true
			}
		}
		if p.i < len(s) && s[p.i] != '\n' {
			return true
		}
		p.i++
	}
	return false
}

// docPassword tells whether a program that takes a password from its input
// gets it from a text written right after it (<<EOF).
func docPassword(s string) bool {
	s = oneLine(s)
	for _, m := range hereDoc.FindAllStringSubmatchIndex(s, -1) {
		if some, _ := readers(s[strings.LastIndexByte(s[:m[0]], '\n')+1 : m[1]]); !some {
			continue
		}
		body, _, _ := strings.Cut(s[m[1]:], "\n"+s[m[4]:m[5]])
		if m[2] < m[3] || anyLiteral(body) {
			return true
		}
	}
	return false
}

// hideArguments hides those passwords in a log or any other text. Where two
// overlap, the one that starts later is hidden.
func hideArguments(s string) string {
	found := append(argPasswords(s, true), fedPasswords(s)...)
	slices.SortFunc(found, func(a, b span) int { return b.from - a.from })
	last := len(s) + 1
	found = slices.DeleteFunc(found, func(w span) bool {
		if w.to > last {
			return true
		}
		last = w.from
		return false
	})
	var out strings.Builder
	at := 0
	for _, w := range slices.Backward(found) {
		out.WriteString(s[at:w.from])
		out.WriteString(Masked)
		at = w.to
	}
	out.WriteString(s[at:])
	return out.String()
}
