package memory

import (
	"regexp"
	"strings"
)

// symptoms are the failures the checks report in their own words
// (internal/netcheck, internal/uptime): first match wins.
var symptoms = []struct {
	key, text string
	re        *regexp.Regexp
}{
	{"oom", "The system killed it for lack of memory", regexp.MustCompile(`(?i)OOMKilled|lack of memory`)},
	{"loop", "It restarts in a loop", regexp.MustCompile(`(?i)restarting in a loop`)},
	{"stopped", "The container is stopped", regexp.MustCompile(`(?i)container is (exited|created|dead|paused|stopped)|container no longer exists`)},
	{"unhealthy", "Its healthcheck fails", regexp.MustCompile(`(?i)healthcheck fails`)},
	{"refused", "It refuses the connection", regexp.MustCompile(`(?i)connection refused`)},
	{"dns", "Its name does not resolve", regexp.MustCompile(`(?i)does not exist in DNS|could not be resolved`)},
	{"route", "There is no route to its machine", regexp.MustCompile(`(?i)no route to`)},
	{"tls", "Its TLS certificate is not valid", regexp.MustCompile(`(?i)TLS certificate`)},
	{"timeout", "It does not answer in time", regexp.MustCompile(`(?i)no (response|ping reply) within`)},
	{"http-5xx", "It answers with a server error (5xx)", regexp.MustCompile(`(?i)answers 5\d\d`)},
	{"http-4xx", "It refuses the request (4xx)", regexp.MustCompile(`(?i)answers 4\d\d`)},
}

const other = "other:"

// symptomOf classifies what a check said. A symptom without a class is only
// equal to itself, numbers aside.
func symptomOf(message string) (key, text string) {
	for _, s := range symptoms {
		if s.re.MatchString(message) {
			return s.key, s.text
		}
	}
	said := quoted(message, maxSymptom-20)
	if said == "" {
		return other, "Its check fails"
	}
	return other + digits.ReplaceAllString(strings.ToLower(said), "#"), "Its check says “" + said + "”"
}

var digits = regexp.MustCompile(`\d+`)

// classed says that the class means the same on any monitor.
func classed(key string) bool { return key != "" && !strings.HasPrefix(key, other) }
