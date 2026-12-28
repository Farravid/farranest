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

	pipedPassword  = regexp.MustCompile(`(\b(?:echo|printf)[ \t]+(?:-[neE]+[ \t]+)*)` + shellArgs + `([ \t]*\|` + setter + `)`)
	stringPassword = regexp.MustCompile(`(\b(?:chpasswd|passwd)\b[^|;&\n]*<<<[ \t]*)("(?:[^"\\]|\\.)*"|'[^']*'|[^\s;&|]+)()`)
	herePassword   = regexp.MustCompile(`(\b(?:chpasswd|passwd)\b[^|;&\n]*<<-?[ \t]*["']?\w+["']?[^\n]*\n)((?:[^\n:]+:[^\n]*(?:\n|$))+)()`)

	onlyVariable = regexp.MustCompile(`^["']?(?:[\w.${}-]+:)?\$(?:\w+|\{\w+\}|\([^()]*\))(?:\\n)?["']?$`)
)

func hideStdin(s string) string {
	for _, re := range []*regexp.Regexp{pipedPassword, stringPassword, herePassword} {
		s = re.ReplaceAllStringFunc(s, func(all string) string {
			m := re.FindStringSubmatch(all)
			if v := strings.TrimSpace(m[2]); v == "" || onlyVariable.MatchString(v) {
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
