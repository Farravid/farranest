package redact

import (
	"regexp"
	"strings"
)

// passwd and chpasswd read the password from their input, so nothing next to
// it says what it is: only the program at the end of the line does.
var (
	shellArgs = `((?:"(?:[^"\\]|\\.)*"|'[^']*'|\\.|[^|;&"'\\\n])*?)`
	setter    = `(?:[^;&\n]*\b(?:chpasswd|passwd\b[^|;&\n]*--stdin)|[ \t]*(?:sudo[ \t]+(?:-\S+[ \t]+)*)?(?:/\S+/)?passwd)\b`

	// looker is a program that finds the name in a text instead of running it.
	looker = `[ \t]*(?:sudo[ \t]+)?(?:grep|egrep|fgrep|rg|pgrep|man|which|type|whereis|command[ \t]+-v|ls|stat|getent)\b`

	pipedPassword  = regexp.MustCompile(`(\b(?:echo|printf)[ \t]+(?:-[neE]+[ \t]+)*)` + shellArgs + `([ \t]*\|` + setter + `)`)
	stringPassword = regexp.MustCompile(`((?:^|bin/|[^\w./-])(?:chpasswd|passwd)\b[^|;&\n]*<<<[ \t]*)("(?:[^"\\]|\\.)*"|'[^']*'|[^\s;&|]+)()`)
	herePassword   = regexp.MustCompile(`((?:^|bin/|[^\w./-])(?:chpasswd|passwd)\b[^|;&\n]*<<-?[ \t]*["']?\w+["']?[^\n]*\n)((?:[^\n:]+:[^\n]*(?:\n|$))+)()`)

	onlyLooks = regexp.MustCompile(`^[ \t]*\|` + looker + `[^|]*$`)
)

func hideStdin(s string) string {
	for _, re := range []*regexp.Regexp{pipedPassword, stringPassword, herePassword} {
		s = re.ReplaceAllStringFunc(s, func(all string) string {
			m := re.FindStringSubmatch(all)
			if v := strings.TrimSpace(m[2]); v == "" || !anyLiteral(v) || onlyLooks.MatchString(m[3]) {
				return all
			}
			if strings.HasSuffix(m[2], "\n") {
				return m[1] + Masked + "\n" + m[3]
			}
			return m[1] + Masked + m[3]
		})
	}
	return s
}

// To refuse a command, what is known to be safe is listed and all the rest is
// refused: a person can write it again, and a password that passes is kept in
// the chat, the audit log and the AI provider.
var (
	joined = strings.NewReplacer("\\\n", " ", "||", ";", "|&", "|")
	pipeNL = regexp.MustCompile(`\|\s+`)
	// Without ; & or a line break in the quotes: a quote opened before would
	// take the commands that follow for a text to look for.
	looks = regexp.MustCompile(`(^|[;&|\n])` + looker + "(?:\"(?:[^\"$`;&\n]|\\$[^(])*\"|'[^';&\n]*'|[^|;&\\n\"'`$])*")

	runsSetter = regexp.MustCompile(`(?:^|bin/|[^\w./-])(chpasswd|(?:smb)?passwd)((?:[ \t]+[\w./@=,-]+)*)(?:$|[^\w./-])`)
	otherInput = regexp.MustCompile(`<|--stdin|\bexpect\b`)
	noPassword = regexp.MustCompile(`[ \t](?:-[Slude]|--(?:status|lock|unlock|delete|expire|help))(?:[ \t]|$)`)
	// openssl passwd makes a hash, here from a file nobody wrote before.
	hashesFile  = regexp.MustCompile(`\$\([ \t]*openssl[ \t]+passwd(?:[ \t]+-[\w-]+)*[ \t]*<[ \t]*[\w./~-]+[ \t]*\)`)
	safeSetting = regexp.MustCompile(safeSetter())
)

// safeSetter is a command that sets passwords from files or variables, from
// where the text starts: a variable or a file filled before, with the password
// in view, is not among what may come first.
func safeSetter() string {
	const (
		file  = `[\w./~-]+`
		value = "\\$(?:[A-Za-z_]\\w*|\\{[A-Za-z_]\\w*\\}|\\((?:cat|head|openssl[ \\t]+rand)\\b[^()|;&<>'\"`$\\n]*\\))"
		one   = `(?:(?:[\w.-]+|` + value + `):)?(?:%s|` + value + `)`
		text  = one + `(?:\\n` + one + `)*(?:\\n)?`
		// The shell replaces nothing in single quotes: $NAME is a password there.
		fixed = `(?:[\w.-]+:)?%s(?:\\n(?:[\w.-]+:)?%s)*(?:\\n)?`
		word  = `(?:"` + text + `"|'` + fixed + `'|` + text + `)`
		first = `(?:(?:export[ \t]+)?[A-Za-z_]\w*=(?:"` + value + `"|` + value + `)|read[ \t]+(?:-r[ \t]+)?[A-Za-z_]\w*[ \t]*<[ \t]*` + file + `|set[ \t]+-\w+(?:[ \t]+pipefail)?)[ \t]*(?:;|&&|\n)\s*`
		from  = `(?:(?:sudo[ \t]+)?(?:cat|head|tail)(?:[ \t]+` + file + `)+|(?:echo|printf)(?:[ \t]+-[neE]+)*(?:[ \t]+` + word + `)+)[ \t]*\|[ \t]*`
		run   = `(?:[\w./:@-]+[ \t]+)*(?:[\w./-]*/)?(?:chpasswd|(?:smb)?passwd)(?:[ \t]+[\w./@=,-]+)*`
		input = `[ \t]*(?:<[ \t]*` + file + `|<<<[ \t]*` + word + `)`
		quiet = `[ \t]*\d?>>?[ \t]*(?:&\d|` + file + `)`
	)
	return `^\s*(?:` + first + `)*(?:` + from + `)?` + run + `(?:` + input + `)?(?:` + quiet + `)*[ \t]*(?:$|;|&&|\n)`
}

// FeedsPassword tells whether a command could carry a password in its text: it
// runs chpasswd, or passwd with an input that is not the terminal, or it writes
// one as an argument or to the input of another program (shell.go).
func FeedsPassword(s string) bool {
	if len(argPasswords(s, false)) > 0 || len(fedPasswords(s)) > 0 || docPassword(s) {
		return true
	}
	if !prints.MatchString(s) && !strings.Contains(s, "<<") && !strings.Contains(s, "tee") {
		s = hashesFile.ReplaceAllString(s, "$$HASH")
	}
	s = looks.ReplaceAllString(pipeNL.ReplaceAllString(joined.Replace(s), "| "), "${1}true")
	for setsPassword(s) {
		safe := safeSetting.FindString(s)
		if safe == "" {
			return true
		}
		s = s[len(safe):]
	}
	return false
}

func setsPassword(s string) bool {
	for _, m := range runsSetter.FindAllStringSubmatchIndex(s, -1) {
		if s[m[2]:m[3]] == "chpasswd" {
			return true
		}
		if (strings.Contains(s[:m[2]], "|") || otherInput.MatchString(s)) && !noPassword.MatchString(s[m[4]:m[5]]) {
			return true
		}
	}
	return false
}
