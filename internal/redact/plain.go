package redact

import (
	"regexp"
	"strings"
)

// What has the name of a secret and is not one. Hiding it would hide the fault
// itself: a switch that is off, a limit, the file a secret should be in. In
// doubt a value is hidden.
var (
	innocent   = regexp.MustCompile(`(?i)compass|(?:by|sur|tres)pass|passive|pass-?through|passenger`)
	switchVal  = regexp.MustCompile(`(?i)^(?:true|false|yes|no|on|off|null|none|~)$`)
	fileName   = regexp.MustCompile(`(?i)_FILE$`)
	fileVal    = regexp.MustCompile(`^\.{0,2}/[A-Za-z0-9_./-]+$`)
	limitName  = regexp.MustCompile(`(?i)(?:(?:max|min|num|total|prompt|completion|input|output|context)[a-z_-]*tokens?|[_-](?:timeout|ttl|lifetime|max_?age|interval|length|port|limit|retries)(?:[_-](?:ms|seconds|minutes|hours|days))?)$`)
	limitVal   = regexp.MustCompile(`(?i)^-?[0-9]{1,7}(?: ?(?:ms|s|m|h|d|w|sec|seconds|min|minutes|hours|days))?$`)
	requestVar = regexp.MustCompile(`^\$(?:http|upstream_http|sent_http|cookie|arg)_[a-z0-9_]+$`) // nginx's
)

// plain says that a value may be shown though its name looks secret.
func plain(name, v string) bool {
	v = strings.Trim(v, `"' `+"\t;,")
	return switchVal.MatchString(v) || requestVar.MatchString(v) ||
		fileName.MatchString(name) && fileVal.MatchString(v) ||
		limitName.MatchString(name) && limitVal.MatchString(v)
}

// secretName goes by the wide list, but «compass» holds no password.
func secretName(name string) bool {
	return secretKey.MatchString(name) && (!innocent.MatchString(name) || secretKey.MatchString(innocent.ReplaceAllString(name, "")))
}
