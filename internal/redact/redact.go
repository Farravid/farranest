// Package redact hides secrets in text that leaves a machine or reaches a
// person or an AI: compose and .env files, configuration, logs and command
// lines. It goes by names and shapes, so it is a best effort: a secret with an
// ordinary name and shape gets through (docs/threat-model.md).
package redact

import (
	"regexp"
	"strings"
)

// Masked replaces a secret value.
const Masked = "‹hidden›"

var (
	secretKey = regexp.MustCompile(`(?i)PASS|PWD|PSK|PW(?:_|$)|CREDS(?:_|$)|CONNECTION_?STRING|JWT|BEARER|MNEMONIC|_PAT$|PLEX_CLAIM|SECRET|TOKEN|KEY|CREDENTIAL|AUTH|SALT|PRIVATE|DSN|DATABASE_URL|URI|WEBHOOK|COOKIE|SESSION`)
	// Values that are secret whatever the variable is called: the userinfo of
	// a URL (redis://:pw@host, https://token@host) …
	urlUserinfo = regexp.MustCompile(`((?:[A-Za-z][A-Za-z0-9+.-]*:|^|[\s"'=])//)[^\s/'"\[\]]+@`)
	// … and the argument after a secret-looking flag or curl's -u, inline
	// (--db-pass=x, --db-pass x, "--db-pass","x", -u admin:pw).
	secretFlag    = `(?i)(?:--?[A-Za-z0-9_-]*(?:pass|pwd|token|secret|key|auth|credential)[A-Za-z0-9_-]*|-u)`
	secretFlagArg = regexp.MustCompile(`((?:^|[\s"'\[,])` + secretFlag + `)(=|\s+|["']\s*,\s*["']?)([^\s"',\]]+)`)
	// A list item that is only the flag: its value is the next item.
	secretFlagItem = regexp.MustCompile(`^\s*-\s*["']?` + secretFlag + `["']?\s*$`)
	// EnvLine is an assignment of a .env file.
	EnvLine = regexp.MustCompile(`^(\s*(?:export\s+)?)([A-Za-z_][A-Za-z0-9_]*)(\s*=\s*)(.*)$`)
	// A compose variable: "KEY: value", "- KEY=value", quoted or not.
	composeVar = regexp.MustCompile(`^(\s*(?:-\s*)?["']?)([A-Za-z_][A-Za-z0-9_.-]*)(["']?\s*[:=]\s*)(.*)$`)
)

func maskLines(s string, mask func(line string) string) string {
	ls := strings.Split(s, "\n")
	for i, l := range ls {
		cr := strings.HasSuffix(l, "\r")
		l = strings.TrimSuffix(l, "\r")
		l = mask(l)
		if cr {
			l += "\r"
		}
		ls[i] = l
	}
	return strings.Join(ls, "\n")
}

// Env hides every value of a .env file. What is not an assignment is hidden
// too (the rest of a value on several lines, a file that is no .env), except
// comments, which go as those of any configuration; one that comments out an
// assignment loses its value.
func Env(s string) string {
	return maskLines(s, func(l string) string {
		t := strings.TrimSpace(l)
		if t == "" {
			return l
		}
		if body, ok := strings.CutPrefix(t, "#"); ok {
			if m := EnvLine.FindStringSubmatch(body); m != nil && strings.TrimSpace(m[4]) != "" {
				return "#" + m[1] + m[2] + m[3] + Masked
			}
			return configLine(l)
		}
		m := EnvLine.FindStringSubmatch(l)
		if m == nil {
			return Masked
		}
		if strings.TrimSpace(m[4]) == "" {
			return l
		}
		return m[1] + m[2] + m[3] + Masked
	})
}

// Compose hides the values of variables whose name looks secret, also
// a YAML block value: after "DB_PASSWORD: |" the secret is on the lines below.
// It also hides URL credentials and flag arguments on any line. A line with a
// hidden value can't be edited by the AI (updates.applyEdit).
func Compose(s string) string { return compose(s, false) }

// compose shows what plain says may be shown if keep, which is for reading:
// what the AI edits stays as it was.
func compose(s string, keep bool) string {
	block := -1 // indent of the key whose block value is being hidden
	flagItem := false
	return maskLines(s, func(l string) string {
		if block >= 0 {
			if strings.TrimSpace(l) == "" {
				return l
			}
			if n := indent(l); n > block {
				return l[:n] + Masked
			}
			block = -1
		}
		if flagItem && strings.TrimSpace(l) != "" {
			flagItem = false
			if t := strings.TrimLeft(l, " \t"); strings.HasPrefix(t, "-") {
				return l[:indent(l)] + "- " + Masked
			}
		}
		m := composeVar.FindStringSubmatch(l)
		if m == nil || !secretKey.MatchString(m[2]) || strings.TrimSpace(m[4]) == "" || keep && plain(m[2], m[4]) {
			flagItem = secretFlagItem.MatchString(l)
			l = urlUserinfo.ReplaceAllString(l, "${1}"+Masked+"@")
			return hideFlagArgs(l, keep)
		}
		if v := strings.TrimSpace(m[4]); v[0] == '|' || v[0] == '>' {
			block = indent(l)
		}
		return m[1] + m[2] + m[3] + Masked
	})
}

func hideFlagArgs(l string, keep bool) string {
	var b strings.Builder
	done := 0
	for _, m := range secretFlagArg.FindAllStringSubmatchIndex(l, -1) {
		flag, v := l[m[2]:m[3]], l[m[6]:m[7]]
		if keep && (plain(flag, v) || strings.HasSuffix(flag, "-u") && containerIDs(l[:m[0]], v)) {
			continue
		}
		b.WriteString(l[done:m[6]])
		b.WriteString(Masked)
		done = m[7]
	}
	return b.String() + l[done:]
}
