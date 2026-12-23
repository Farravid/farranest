package redact

import (
	"regexp"
	"strings"
)

// What has the name of a secret and is not one. Hiding it would hide the fault
// itself: a switch that is off, a limit, the file a secret should be in. Every
// exception takes the whole name and the whole value: a part of a word is not
// enough («admin_token» holds «min_token»). In doubt a value is hidden.
var (
	switchVal  = regexp.MustCompile(`(?i)^(?:true|false|yes|no|on|off|null|none|~)$`)
	fileName   = regexp.MustCompile(`(?i)_FILE$`)
	fileVal    = regexp.MustCompile(`^(?:(?:/[A-Za-z0-9_.-]+){2,}|(?:\.{1,2}|~)(?:/[A-Za-z0-9_.-]+)+)$`)
	tokensName = regexp.MustCompile(`(?i)^(?:[a-z0-9]+[_.-])*max[_-]?tokens$`)
	tokensVal  = regexp.MustCompile(`^[0-9]{1,7}$`)
	timeName   = regexp.MustCompile(`(?i)^(?:[a-z0-9]+[_.-])*session[_-]timeout$`)
	timeVal    = regexp.MustCompile(`(?i)^[0-9]{1,5} ?(?:ms|s|m|h|d|w|sec|seconds|min|minutes|hours|days)?$`)
	requestVar = regexp.MustCompile(`^\$(?:http|upstream_http|sent_http|cookie|arg)_[a-z0-9_]+;?$`) // nginx's
)

// plain says that a value may be shown though its name looks secret.
func plain(name, v string) bool {
	name = strings.TrimLeft(name, "- \t\"'[,")
	v = strings.Trim(v, `"' `+"\t;,")
	return switchVal.MatchString(v) ||
		fileName.MatchString(name) && fileVal.MatchString(v) ||
		tokensName.MatchString(name) && tokensVal.MatchString(v) ||
		timeName.MatchString(name) && timeVal.MatchString(v)
}

var (
	// «cannot fetch token: 401 Unauthorized»: there is no token to show.
	fetching   = regexp.MustCompile(`(?i)(?:cannot|can't|could not|couldn't|failed to|unable to) (?:fetch|get|obtain|retrieve|acquire) (?:the |a |an )?$`)
	fetchError = regexp.MustCompile(`^(?:[45][0-9]{2} (?:Bad|Unauthorized|Forbidden|Not|Method|Request|Too|Internal|Service|Gateway)\b|context (?:deadline|canceled)\b|dial (?:tcp|udp|unix)\b|connection (?:refused|reset|timed)\b|unexpected (?:status|EOF)\b|(?:Get|Post) \\*"https?://)`)
	// «Unexpected token: "}"».
	unexpected = regexp.MustCompile(`(?i)\bunexpected $`)
	noToken    = regexp.MustCompile(`^["'\\]*[][{}()<>;:,.=+*/|&!?@#%^~$-]{1,2}(?:["'\\\s]|$)`)
	// A line that only counts tests: «pass=30 fail=1».
	testCount = regexp.MustCompile(`^[0-9]{1,4}(?:,? (?:skip|warn|fail|total)[=:] ?[0-9]{1,4})*,? fail[=:] ?[0-9]{1,4}(?:,? (?:skip|warn|total)[=:] ?[0-9]{1,4})*\s*$`)
)

// noSecret says that the name at s[from:to] in a log, with its value at at, is
// not that of a secret.
func noSecret(s string, from, to, at int) bool {
	name, sep, before, rest := s[from:to], s[to:at], s[max(0, from-40):from], s[at:min(at+100, len(s))]
	switch strings.ToLower(name) {
	case "pwd", "oldpwd":
		return name == strings.ToUpper(name) && strings.HasPrefix(rest, "/")
	case "compass":
		return sep == ": " && (name == "compass" || name == "Compass" || name == "COMPASS") // not comPass
	case "token":
		return sep == ": " && (fetching.MatchString(before) && fetchError.MatchString(rest) ||
			unexpected.MatchString(before) && noToken.MatchString(rest))
	case "pass":
		if from > 0 && s[from-1] != '\n' {
			return false
		}
		line, _, whole := strings.Cut(rest, "\n")
		return (whole || at+len(rest) == len(s)) && testCount.MatchString(line)
	}
	return false
}

// inAddress says that a name at i is a parameter of an address, where the next
// & starts another; in the body of a form the value may hold one unescaped.
func inAddress(s string, i int) bool {
	word := s[max(0, i-400):i]
	word = word[strings.LastIndexAny(word, " \t\n\"'`")+1:]
	q := strings.IndexByte(word, '?')
	return q >= 0 && (word[0] == '/' || strings.Contains(word[:q], "://"))
}

var (
	userIDs = regexp.MustCompile(`^[0-9]{1,5}:[0-9]{1,5}(?:$|[\s"',\]])`)
	// docker run and its flags, up to the end: after the image they are others'.
	dockerFlags = regexp.MustCompile(`\b(?:docker|podman|nerdctl)\s+(?:run|exec|create)(?:\s+(?:-(?:d|i|t|it|ti|dit|itd)|--(?:rm|init|privileged|detach|interactive|tty|read-only)|(?:-[vpewhm]|--(?:name|volume|publish|env|workdir|hostname|network|net|restart|mount|label|memory|cpus|device|cap-add|cap-drop|security-opt|add-host|env-file|pull|platform|gpus))[= ][^\s"']+))*\s*$`)
)

// containerIDs says that ids, the value of a -u or --user, are the user and
// group of a container.
func containerIDs(before, ids string) bool {
	before = before[max(0, len(before)-400):]
	return userIDs.MatchString(ids) && (strings.Contains(before, "docker") || strings.Contains(before, "podman") || strings.Contains(before, "nerdctl")) &&
		dockerFlags.MatchString(before)
}
