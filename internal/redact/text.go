package redact

import (
	"regexp"
	"strings"
)

// narrowKey are the names that hold a secret also in prose: a log says «auth:
// failed» or «session: opened», and hiding that would hide the fault.
const narrowKey = `[A-Za-z0-9_.-]*(?:pass(?:word|wd|phrase|code)?|passwd|pwd|secret|token|credential|api[_-]?key|access[_-]?key|private[_-]?key|encryption[_-]?key|master[_-]?key|auth[_-]?key|webhook[_-]?url)[A-Za-z0-9_-]*`

const value = `("(?:[^"\\]|\\.)*"|'[^']*'|[^\s"',;&<>\])}]+)`

var (
	pemInline = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|$)`)
	pemBegin  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY`)
	pemEnd    = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY`)
	// Shapes of well-known tokens, and JWTs.
	knownToken = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|sk-[A-Za-z0-9_-]{16,}|tskey-[A-Za-z0-9-]{10,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*)`)
	authHeader = regexp.MustCompile(`(?i)((?:authorization|cookie)["']?\s*[:=]\s*["']?)([^"'\r\n]+)`)
	bearer     = regexp.MustCompile(`(?i)\b(bearer\s+)([A-Za-z0-9+/_.=~-]{8,})`)
	inline     = regexp.MustCompile(`(?i)(` + narrowKey + `)(["']?\s*(?::=|=>|[:=])\s*)` + value)
	longFlag   = regexp.MustCompile(`(?i)((?:^|[\s"'\[,])--?[A-Za-z0-9_-]*(?:pass|pwd|token|secret|key|auth|credential)[A-Za-z0-9_-]*)(=|\s+|["']\s*,\s*["']?)` + value)
	// curl -u user:pass, smbclient -U user%pass.
	userFlag = regexp.MustCompile(`((?:^|[\s"'\[,])-[uU]["']?\s*,?\s*["']?[^\s"':%]+[:%])([^\s"',\]]+)`)
	// What follows «token:» in a log when it says what happened to it.
	state = regexp.MustCompile(`(?i)^["']?(?:|null|nil|none|empty|unset|true|false|yes|no|not|is|was|the|a|an|for|in|expired|expires|invalid|missing|required|incorrect|wrong|failed|failure|error|rejected|denied|unknown|unauthorized|mismatch|ok|valid|accepted|changed|\[?redacted\]?|\*+|‹hidden›)["']?$`)
	count = regexp.MustCompile(`^[0-9]{1,7}$`)
)

// Text hides the secrets a log line, a unit's definition or any other text
// shows by its shape or by the name next to it.
func Text(s string) string {
	if strings.Contains(s, "PRIVATE KEY") {
		s = pemInline.ReplaceAllString(s, Masked)
	}
	s = urlUserinfo.ReplaceAllString(s, "${1}"+Masked+"@")
	s = authHeader.ReplaceAllString(s, "${1}"+Masked)
	s = bearer.ReplaceAllString(s, "${1}"+Masked)
	s = knownToken.ReplaceAllString(s, Masked)
	s = named(inline, s)
	s = named(longFlag, s)
	return userFlag.ReplaceAllString(s, "${1}"+Masked)
}

func named(re *regexp.Regexp, s string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		p := re.FindStringSubmatch(m)
		if state.MatchString(p[3]) || strings.HasSuffix(strings.ToLower(p[1]), "tokens") && count.MatchString(p[3]) {
			return m
		}
		return p[1] + p[2] + quoted(p[3])
	})
}

func quoted(v string) string {
	if v[0] == '"' || v[0] == '\'' {
		return v[:1] + Masked + v[:1]
	}
	return Masked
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
		if i == 0 {
			prog = a[strings.LastIndexByte(a, '/')+1:]
		}
		switch m := assignArgv.FindStringSubmatch(a); {
		case hide:
			hide = false
			if strings.HasPrefix(a, "-") && len(a) > 1 && !strings.ContainsAny(a, " \t") {
				hide = secretFlagArgv.MatchString(a) // the flag before took no value
				a = Text(a)
			} else {
				a = Masked
			}
		case i > 0 && secretFlagArgv.MatchString(a):
			hide = true
		case m != nil && secretKey.MatchString(m[2]):
			a = m[1] + m[2] + "=" + Masked
		case i > 0 && len(a) > 2 && strings.HasPrefix(a, "-p") && !strings.HasPrefix(a, "-port") && shortPass(prog):
			a = "-p" + Masked
		case i > 0 && (a == "-p" && prog == "sshpass" || a == "-a" && prog == "redis-cli" || a == "-w" && strings.HasPrefix(prog, "ldap")):
			hide = true
		default:
			a = Text(a)
		}
		out = append(out, a)
	}
	return Text(strings.Join(out, " "))
}

func shortPass(prog string) bool {
	return prog == "sshpass" || prog == "7z" || strings.HasPrefix(prog, "mysql") || strings.HasPrefix(prog, "mariadb")
}

var (
	// {"password": "x"} and password="x" anywhere in a line, by the wide list of names.
	jsonPair = regexp.MustCompile(`(["']?)([A-Za-z_][A-Za-z0-9_.-]*)(["']?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|'[^']*')`)
	xmlValue = regexp.MustCompile(`(<([A-Za-z_][\w:.-]*)(?:\s[^>]*)?>)([^<]+)`)
	// requirepass x, auth-token x: name and value apart by spaces (redis, nginx, openvpn).
	directive = regexp.MustCompile(`(?i)^(\s*` + narrowKey + `|\s*masterauth)(\s+)([^\s=:].*)$`)
	// A secret-looking name with its values on the lines below.
	openKey  = regexp.MustCompile(`^\s*(?:-\s*)?["']?([A-Za-z_][A-Za-z0-9_.-]*)["']?\s*[:=]\s*(\[|"""|''')?\s*$`)
	bareItem = regexp.MustCompile(`^(\s*(?:-\s+)?)("[^"]*"|'[^']*'|[^\s:={}\[\]#][^\s:={}\[\]]*)(\s*,?\s*)$`)
	comment  = regexp.MustCompile(`^(\s*(?:#|//|;)+\s?)(.*)$`)
)

// Config hides the secrets of a configuration file, whatever its format: YAML
// (compose included), JSON, TOML, INI, XML or «name value» lines. It would
// rather hide too much.
func Config(s string) string {
	pem, open, triple := false, -1, ""
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	s = maskLines(s, func(l string) string {
		if pem {
			pem = !pemEnd.MatchString(l)
			return Masked
		}
		if pemBegin.MatchString(l) && !pemEnd.MatchString(l) {
			pem = true
			return Masked
		}
		if triple != "" {
			if strings.Contains(l, triple) {
				triple = ""
			}
			return Masked
		}
		if open >= 0 && strings.TrimSpace(l) != "" {
			m := bareItem.FindStringSubmatch(l)
			if m != nil && (indent(l) > open || strings.HasPrefix(strings.TrimSpace(l), "- ") && indent(l) == open) {
				return m[1] + Masked + m[3]
			}
			open = -1
		}
		if m := openKey.FindStringSubmatch(l); m != nil && secretKey.MatchString(m[1]) && !strings.EqualFold(m[1], "secrets") {
			if len(m[2]) == 3 {
				triple = m[2]
			} else {
				open = indent(l)
			}
			return l
		}
		return l
	})
	s = maskLines(s, func(l string) string {
		if m := comment.FindStringSubmatch(l); m != nil {
			return m[1] + configLine(Compose(m[2]))
		}
		return l
	})
	return maskLines(Compose(s), configLine)
}

func configLine(l string) string {
	l = jsonPair.ReplaceAllStringFunc(l, func(m string) string {
		p := jsonPair.FindStringSubmatch(m)
		if !secretKey.MatchString(p[2]) || len(p[4]) == 2 {
			return m
		}
		return p[1] + p[2] + p[3] + quoted(p[4])
	})
	l = xmlValue.ReplaceAllStringFunc(l, func(m string) string {
		p := xmlValue.FindStringSubmatch(m)
		if !secretKey.MatchString(p[2]) || strings.TrimSpace(p[3]) == "" {
			return m
		}
		return p[1] + Masked
	})
	if m := directive.FindStringSubmatch(l); m != nil {
		return m[1] + m[2] + Masked
	}
	return Text(l)
}

var (
	unitAssign = regexp.MustCompile(`("?)([A-Za-z_][A-Za-z0-9_]*)=("[^"]*"|'[^']*'|[^"'\s\\][^"\s]*)`)
	unitEnv    = regexp.MustCompile(`^\s*Environment\s*=`)
	unitCred   = regexp.MustCompile(`^(\s*SetCredential(?:Encrypted)?\s*=\s*[^:\s]+:)(.+)$`)
	directives = regexp.MustCompile(`^\s*[A-Z][A-Za-z]*\s*=`)
	quotedEnv  = regexp.MustCompile(`(["'])([A-Za-z_][A-Za-z0-9_]*)=([^"']+)(["'])`)
)

// Unit hides the secrets of a systemd unit file: what its Environment= lines
// give to secret-looking names, its credentials and what Text recognises.
func Unit(s string) string {
	env, cred := false, false
	return Text(maskLines(s, func(l string) string {
		more := strings.HasSuffix(strings.TrimRight(l, " \t\r"), `\`)
		defer func() { env, cred = env && more, cred && more }()
		if cred {
			return Masked
		}
		if m := unitCred.FindStringSubmatch(l); m != nil {
			cred = true
			return m[1] + Masked
		}
		head := ""
		if unitEnv.MatchString(l) {
			env = true
			head = l[:strings.IndexByte(l, '=')+1]
		} else if !env || directives.MatchString(l) {
			return l
		}
		l = quotedEnv.ReplaceAllStringFunc(l[len(head):], func(m string) string {
			p := quotedEnv.FindStringSubmatch(m)
			if !secretKey.MatchString(p[2]) {
				return m
			}
			return p[1] + p[2] + "=" + Masked + p[4]
		})
		return head + unitAssign.ReplaceAllStringFunc(l, func(m string) string {
			p := unitAssign.FindStringSubmatch(m)
			if !secretKey.MatchString(p[2]) || strings.HasPrefix(p[3], Masked) {
				return m
			}
			return p[1] + p[2] + "=" + Masked
		})
	}))
}
