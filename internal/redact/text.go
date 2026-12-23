package redact

import (
	"regexp"
	"slices"
	"strings"
)

// narrowKey are the names that hold a secret also in prose: a log says «auth:
// failed» or «session: opened», and hiding that would hide the fault.
const narrowKey = `[A-Za-z0-9_.-]*(?:pass(?:word|wd|phrase|code)?|passwd|pwd|psk|secret|token|credential|pre[_-]?shared[_-]?key|(?:api|access|private|encryption|master|auth|client|signing|shared|session)[_-]?key|webhook[_-]?url)[A-Za-z0-9_-]*`

// assign is what goes between a name and its value, also in JSON that is
// itself inside a text in quotes.
const assign = `\\*["']?[ \t]*(?::=|=>|[:=])[ \t]*`

// space also takes the end of a line that goes on in the next.
const space = `(?:[ \t]|\\\r?\n)+`

// nextArg goes between a flag and its value, in a command or in a list.
const nextArg = `(?:` + space + `|\\*["']?[ \t]*,[ \t]*)`

var (
	pemInline = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|$)`)
	pemBegin  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY`)
	pemEnd    = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY`)
	// Shapes of well-known tokens, JWTs and password hashes.
	knownToken = regexp.MustCompile(`(?:\b(?:tk_[A-Za-z0-9]{20,}|[rs]k_(?:live|test)_[A-Za-z0-9]{10,}|AIza[A-Za-z0-9_-]{30,}|npm_[A-Za-z0-9]{30,}|hvs\.[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|sk-[A-Za-z0-9_-]{16,}|tskey-[A-Za-z0-9-]{10,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*)|\$(?:2[aby]|5|6|y|argon2[a-z]*)\$[A-Za-z0-9./$=,+-]{20,})`)
	bearer     = regexp.MustCompile(`(?i)\b(bearer\s+)([A-Za-z0-9+/_.=~-]{8,})`)
	colours    = regexp.MustCompile(`\x1b\[[0-9;:?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\\(?:u001[bB]|x1[bB]|033|e)\[[0-9;]*m`)
	botToken   = regexp.MustCompile(`(/bot[0-9]+:|\b[0-9]{8,10}:AA)[A-Za-z0-9_-]+`)
	urlSecret  = regexp.MustCompile(`(?i)([?&](?:key|auth|[a-z0-9_-]*sig(?:nature)?)=|hooks\.slack\.com/[a-z]+/|discord(?:app)?\.com/api/(?:v[0-9]+/)?webhooks/[0-9]+/)[^\s"'<>&#/][^\s"'<>&#]*`)
	// What follows «token:» in a log when it says what happened to it.
	state = regexp.MustCompile(`(?i)^["']?(?:|null|nil|none|empty|unset|true|false|yes|no|not|is|was|the|a|an|for|in|expired|expires|invalid|missing|required|incorrect|wrong|failed|failure|error|rejected|denied|unknown|unauthorized|mismatch|ok|valid|accepted|changed|\[?redacted\]?|\*+|‹hidden›)["']?$`)
	count = regexp.MustCompile(`^[0-9]{1,7}$`)
	// … and when what follows is an error, or what a parser did not expect.
	tokenError = regexp.MustCompile(`(?i)^(?:[45][0-9]{2}|context|dial|connection|connect|unexpected|timeout|EOF|cannot|could|can't|request|response|status|server|lookup|net/http|(?:Get|Post) "https?)[ :,"]`)
	unexpected = regexp.MustCompile(`(?i)unexpected $`)
	noToken    = regexp.MustCompile(`^["'\\]*(?:<|[^A-Za-z0-9\s"'\\]{1,3}["'\s\\]|[^A-Za-z0-9\s"'\\]{1,3}$)`)
	testCount  = regexp.MustCompile(`(?i)^[0-9]{1,6}(?:[ ,;]+[a-z]+[=:] ?[0-9]{1,6})*[ ,;]+fail(?:ed|ures?)?[=:] ?[0-9]`)
	ports      = regexp.MustCompile(`^[0-9.:]*[0-9]:[0-9]+$`)
)

var (
	named = rule{
		re: regexp.MustCompile(`(?i)(` + narrowKey + `)(` + assign + `)`),
		name: func(s string, m []int) (ending, bool) {
			name, sep, rest := s[m[2]:m[3]], s[m[4]:m[5]], s[m[1]:min(m[1]+80, len(s))]
			low := strings.ToLower(name)
			switch {
			case innocent.MatchString(name) && !narrowName.MatchString(innocent.ReplaceAllString(name, "")),
				(name == "PWD" || name == "OLDPWD") && strings.HasPrefix(rest, "/"),
				low == "pass" && testCount.MatchString(rest),
				sep == ": " && strings.HasSuffix(low, "token") && tokenError.MatchString(rest),
				low == "token" && unexpected.MatchString(s[max(0, m[2]-11):m[2]]) && noToken.MatchString(rest):
				return 0, false
			case sep == "=" && m[2] > 0 && (s[m[2]-1] == '?' || s[m[2]-1] == '&'):
				return atQuery, true
			}
			return bareEnd(sep), true
		},
		keep: func(name, _, v string) bool {
			return plain(name, v) || state.MatchString(v) || strings.HasSuffix(strings.ToLower(name), "tokens") && count.MatchString(v)
		},
	}
	longFlag = rule{
		re: regexp.MustCompile(`(?i)((?:^|[\s"'\[,])--?[A-Za-z0-9_-]*(?:pass|pwd|token|secret|key|auth|credential)[A-Za-z0-9_-]*)(=|` + nextArg + `)`),
		name: func(s string, m []int) (ending, bool) {
			return atSpace, s[m[4]:m[5]] == "=" || m[1] == len(s) || s[m[1]] != '-' // the flag took no value
		},
		keep: func(name, _, v string) bool { return state.MatchString(v) || plain(name, v) },
	}
	// curl -u user:pw, curl --user user:pw, smbclient -U user%pw. Not the ids
	// of docker run -u 1000:1000.
	userFlag = rule{
		re: regexp.MustCompile(`((?:^|[\s"'\[,])(?:-[uU]|--(?:proxy-)?user)["']?[ \t=]*,?[ \t]*["']?[^\s"':%]+)([:%])`),
		name: func(s string, m []int) (ending, bool) {
			ids := userIDs.MatchString(s[m[2]:min(m[1]+16, len(s))]) && runsContainer(s[max(0, m[0]-400):m[0]])
			// systemctl --user status x.service: failed
			return atSpace, !ids && m[1] < len(s) && s[m[1]] != ' '
		},
	}
	userIDs = regexp.MustCompile(`[\s"'=][0-9]+:[0-9]+(?:$|[\s"',\]])`)

	// Without a name next to it: what a program says of the password it made
	// for the first start, SQL, Go's MySQL addresses and Caddy's DNS providers.
	firstPassword = rule{
		re:   regexp.MustCompile(`(?i)((?:temporary|initial|generated|default|random|admin|root)[a-z ]{0,30}password (?:is|was|has been|generated|provided|set|for)\b[^\n:=]{0,60})(:[ \t]+)`),
		keep: func(_, _, v string) bool { return state.MatchString(v) },
	}
	sqlPassword = rule{
		re: regexp.MustCompile(`(?i)(identified(?:\s+with\s+\S+)?\s+(?:by|as)(?:\s+password)?|\bpassword)([ \t]+)`),
		name: func(s string, m []int) (ending, bool) {
			q := strings.TrimLeft(s[m[1]:min(m[1]+8, len(s))], `\`)
			return atSpace, q != "" && (q[0] == '\'' || q[0] == '"')
		},
	}
	goMySQL = regexp.MustCompile(`([A-Za-z0-9_.-]+:)\S+@((?:tcp[46]?|unix)\()`)

	// Authorization and Cookie take the rest of the line, or of the text in
	// quotes they are in; also as nginx, Apache or Caddy set them.
	headers = []rule{
		{
			re: regexp.MustCompile(`(?i)(authorization|cookie)(` + assign + `)`),
			name: func(s string, m []int) (ending, bool) {
				if bareEnd(s[m[4]:m[5]]) == atComma {
					return atComma, true
				}
				word, _, _ := strings.Cut(s[m[1]:min(m[1]+40, len(s))], " ")
				// A rule before this one may have hidden only «Bearer».
				word = strings.TrimRight(word, ",;.")
				return atLine, strings.HasPrefix(word, Masked) || !state.MatchString(word)
			},
		},
		{
			re:   regexp.MustCompile(`(?i)((?:_header|header_up|header_down|requestheader[ \t]+[a-z]+)[ \t]+["']?[a-z0-9_-]*(?:authorization|cookie|token|secret|key|auth|password)[a-z0-9_-]*["']?)([ \t]+)`),
			name: func(string, []int) (ending, bool) { return atLine, true },
			keep: func(name, _, v string) bool { return plain(name, v) },
		},
		{
			re:   regexp.MustCompile(`(?i)(authorization)(["', \t]+)((?:basic|bearer|digest|token|apikey)[ \t])`),
			name: func(string, []int) (ending, bool) { return atLine, true },
		},
	}
)

// bareEnd says how a value without quotes ends after this separator: in JSON
// ({"pin":1234,"n":1}) at the comma.
func bareEnd(sep string) ending {
	if t := strings.TrimLeft(sep, `\`); t[0] == '"' || t[0] == '\'' {
		return atComma
	}
	return atSpace
}

var narrowName = regexp.MustCompile(`(?i)` + narrowKey)

var container = regexp.MustCompile(`\b(?:docker|podman|nerdctl)\b`)

// runsContainer says that what follows are docker's own flags, where -u takes
// ids, and not those of a client run through it.
func runsContainer(before string) bool {
	m := container.FindAllStringIndex(before, -1)
	return m != nil && !strings.Contains(before[m[len(m)-1][1]:], "curl") && !strings.Contains(before[m[len(m)-1][1]:], "smb")
}

// client is a program that takes its password in a short flag.
var client = regexp.MustCompile("(?:^|[\\s\"'/=,(\\[;&|`])(mysql[a-z_]*|mariadb[a-z-]*|sshpass|7z[ar]?|unrar|rar|(?:redis|valkey|keydb)-cli|ldap[a-z]+|mongo[a-z]*|mosquitto_[a-z]+|sqlcmd)(?:$|[\"'\\s,])")

// clientFlags are those flags, by the start of the program's name: stuck to
// its value (-pX), in the next argument (-a X) or either.
var clientFlags = []struct {
	prog, flag  string
	stuck, next bool
	rule        rule
}{
	{prog: "mysql", flag: "-p", stuck: true}, {prog: "mariadb", flag: "-p", stuck: true},
	{prog: "7z", flag: "-p", stuck: true}, {prog: "unrar", flag: "-p", stuck: true},
	{prog: "rar", flag: "-hp", stuck: true}, {prog: "rar", flag: "-p", stuck: true},
	{prog: "sshpass", flag: "-p", stuck: true, next: true}, {prog: "ldap", flag: "-w", stuck: true, next: true},
	{prog: "redis-cli", flag: "-a", next: true}, {prog: "valkey-cli", flag: "-a", next: true}, {prog: "keydb-cli", flag: "-a", next: true},
	{prog: "mongo", flag: "-p", next: true}, {prog: "mosquitto_", flag: "-P", next: true}, {prog: "sqlcmd", flag: "-P", stuck: true, next: true},
}

func init() {
	for i := range clientFlags {
		f := &clientFlags[i]
		sep := `()`
		if f.next {
			sep = `(` + nextArg + `)`
			if f.stuck {
				sep += `?`
			}
		}
		if f.stuck && f.next {
			sep = `(` + nextArg + `|)`
		}
		f.rule = rule{
			re:   regexp.MustCompile(`((?:^|[\s"'\[,])` + f.flag + `)` + sep),
			keep: func(_, _, v string) bool { return v == Masked || ports.MatchString(v) || v == "27017" }, // docker run --name mongo -p 80:80
		}
	}
}

// hideClientFlags hides the passwords in the flags of the clients a text
// calls. prog is one called before, in the lines above; it returns the last.
func hideClientFlags(s, prog string) (string, string) {
	if prog == "" && !client.MatchString(s) {
		return s, ""
	}
	ls := strings.SplitAfter(s, "\n")
	for i := 0; i < len(ls); i++ {
		for i+1 < len(ls) && strings.HasSuffix(strings.TrimRight(ls[i], "\r\n"), `\`) {
			ls[i+1] = ls[i] + ls[i+1]
			ls[i] = ""
			i++
		}
		first := map[string]int{}
		if prog != "" {
			first[prog] = 0
		}
		prog = ""
		for _, m := range client.FindAllStringSubmatchIndex(ls[i], -1) {
			prog = ls[i][m[2]:m[3]]
			if _, seen := first[prog]; !seen {
				first[prog] = m[3]
			}
		}
		for _, f := range clientFlags {
			from := -1
			for p, at := range first {
				if strings.HasPrefix(p, f.prog) && (from < 0 || at < from) {
					from = at
				}
			}
			if from >= 0 {
				ls[i], _ = f.rule.hideFrom(ls[i], from)
				for p, at := range first { // what was hidden moved the rest
					first[p] = min(at, from)
				}
			}
		}
	}
	return strings.Join(ls, ""), prog
}

// Text hides the secrets a log line, a unit's definition or any other text
// shows by its shape or by the name next to it. It also drops the colours of
// a terminal, which would come between a name and its value.
func Text(s string) string {
	if strings.ContainsAny(s, "\x1b\\") {
		s = colours.ReplaceAllString(s, "")
	}
	if strings.Contains(s, "PRIVATE KEY") {
		s = pemInline.ReplaceAllString(s, Masked)
	}
	// Most lines of a log have nothing to hide: looking first for a word of
	// each expression is what lets a whole log be searched.
	low := strings.ToLower(s)
	has := func(words ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(low, w) })
	}
	if has("@") {
		s = urlUserinfo.ReplaceAllString(s, "${1}"+Masked+"@")
	}
	if has("/bot", ":aa") {
		s = botToken.ReplaceAllString(s, "${1}"+Masked)
	}
	if has("?", "&", "hooks") {
		s = urlSecret.ReplaceAllString(s, "${1}"+Masked)
	}
	names := has("pass", "pwd", "psk", "secret", "token", "key", "auth", "credential", "cookie", "webhook")
	if names {
		for _, r := range headers {
			s = r.hide(s)
		}
	}
	if has("bearer") {
		s = bearer.ReplaceAllString(s, "${1}"+Masked)
	}
	if has("tk_", "k_live_", "k_test_", "aiza", "npm_", "hvs.", "gh", "glpat-", "sk-", "tskey-", "xox", "akia", "eyj", "$") {
		s = knownToken.ReplaceAllString(s, Masked)
	}
	if names {
		s = longFlag.hide(named.hide(s))
		if has("password") {
			s = sqlPassword.hide(firstPassword.hide(s))
		}
	}
	if has("identified") {
		s = sqlPassword.hide(s)
	}
	if has("@tcp", "@unix(") {
		s = goMySQL.ReplaceAllString(s, "${1}"+Masked+"@${2}")
	}
	if has("-p", "-hp", "-a", "-w") {
		s, _ = hideClientFlags(s, "")
	}
	if has("-u") {
		s = userFlag.hide(s)
	}
	return s
}

// KeyLines hides a private key that a log spreads over several lines: feed it
// every line, in order. Backwards is for a log read from its end.
type KeyLines struct {
	Backwards bool
	left      int
}

// maxKeyLines is the most lines of one key: a log cut in the middle of a key
// must not hide the rest.
const maxKeyLines = 120

var (
	keyBody = regexp.MustCompile(`(?:^|\s)[A-Za-z0-9+/=]*\s*$`)
	keyOnly = regexp.MustCompile(`^\s*[A-Za-z0-9+/]{60,}={0,2}\s*$`)
	hexOnly = regexp.MustCompile(`^\s*[0-9a-fA-F]+\s*$`)
)

// Line returns the line with what is part of a key hidden.
func (k *KeyLines) Line(l string) string {
	start, end := pemBegin, pemEnd
	if k.Backwards {
		start, end = end, start
	}
	switch {
	case start.MatchString(l) && !end.MatchString(l):
		k.left = maxKeyLines
		return Masked
	case k.left > 0 && end.MatchString(l):
		k.left = 0
		return Masked
	case k.left > 0 && (keyBody.MatchString(l) || strings.Contains(l, "Proc-Type:") || strings.Contains(l, "DEK-Info:")):
		k.left--
		return Masked
	case keyOnly.MatchString(l) && !hexOnly.MatchString(l):
		return Masked
	}
	k.left = 0
	return l
}

var (
	secretFlagArgv = regexp.MustCompile(`^` + secretFlag + `$`)
	assignArgv     = regexp.MustCompile(`^(--?)?([A-Za-z_][A-Za-z0-9_.-]*)=(.+)$`)
)

// Command joins a process's arguments with its secrets hidden: the values of
// secret-looking flags and variables, whole even with spaces inside, and the
// short password flags of the usual clients.
func Command(argv []string) string {
	out := make([]string, 0, len(argv))
	prog := ""
	hide := false
	for i, a := range argv {
		if hide {
			hide = false
			if len(out) > 0 && out[len(out)-1] == "-u" && userIDs.MatchString(" "+a) && runsContainer(strings.Join(out, " ")) {
				out = append(out, a)
				continue
			}
			if !strings.HasPrefix(a, "-") || len(a) == 1 || strings.ContainsAny(a, " \t") {
				out = append(out, Masked)
				continue
			} // else the flag before took no value
		}
		masked, next := clientArg(prog, a)
		switch m := assignArgv.FindStringSubmatch(a); {
		case i > 0 && (next || secretFlagArgv.MatchString(a)):
			hide = true
		case m != nil && secretName(m[2]) && !plain(m[2], m[3]):
			a = m[1] + m[2] + "=" + Masked
		case masked != "":
			a = masked
		default:
			if base := a[strings.LastIndexByte(a, '/')+1:]; client.FindString(base) == base && base != "" {
				prog = base
			}
			a = Text(a)
		}
		out = append(out, a)
	}
	return Text(strings.Join(out, " "))
}

// clientArg looks at one argument of a client: masked is it without the
// password it carries, and next says that the following one is a password.
func clientArg(prog, a string) (masked string, next bool) {
	for _, f := range clientFlags {
		if prog == "" || !strings.HasPrefix(prog, f.prog) || !strings.HasPrefix(a, f.flag) {
			continue
		}
		if a == f.flag {
			return "", f.next
		}
		if f.stuck {
			return f.flag + Masked, false
		}
	}
	return "", false
}
