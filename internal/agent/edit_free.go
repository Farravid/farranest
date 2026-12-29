package agent

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// machineSize is how much of the machine an app could ask for.
type machineSize struct{ memory, cpus float64 }

// freeKeys are the settings of a service that change without a person: how
// much it may use, whether it starts again by itself and how patiently its
// health is checked. None of them opens, exposes, mounts, runs or loses
// anything. Each says which values are usual: another one, or none, needs a
// person, and so does a key that is not here. ai-assistant.md on the website has the
// same list.
var freeKeys = map[string]func(any, machineSize) bool{
	"mem_limit": memorySize, "mem_reservation": memorySize, "memswap_limit": memorySize, "shm_size": memorySize,
	"deploy.resources.limits.memory": memorySize, "deploy.resources.reservations.memory": memorySize,
	"cpus": cpuShare, "deploy.resources.limits.cpus": cpuShare, "deploy.resources.reservations.cpus": cpuShare,
	"cpu_shares": between(64, 8192),
	"pids_limit": between(10, 32768), "deploy.resources.limits.pids": between(10, 32768),
	"restart":                    nil, // oddValue
	"stop_grace_period":          lasting(time.Second, 10*time.Minute),
	"healthcheck.interval":       lasting(time.Second, 10*time.Minute),
	"healthcheck.start_interval": lasting(time.Second, 10*time.Minute),
	"healthcheck.timeout":        lasting(time.Second, 10*time.Minute),
	"healthcheck.start_period":   lasting(0, 30*time.Minute),
	"healthcheck.retries":        between(1, 30),
}

func freeKey(p []string, service string) bool {
	if len(p) < 3 || p[0] != "services" || p[1] != service {
		return false
	}
	_, ok := freeKeys[strings.Join(p[2:], ".")]
	return ok
}

// oddValue says why a person has to look at a setting of freeKeys, with a
// place for its name; "" if there is no reason to. b and a are its value
// before and after, once Docker Compose has read the files.
func oddValue(key []string, b, a any, m machineSize) string {
	k := strings.Join(key, ".")
	usual := freeKeys[k]
	switch {
	case a == nil:
		return "it takes %s away"
	case k == "restart":
		always := func(v any) bool { return v == "always" || v == "unless-stopped" }
		if s, _ := a.(string); always(a) || strings.HasPrefix(s, "on-failure") && !always(b) {
			return ""
		}
		return "with the new value of %s the app no longer starts by itself"
	case !usual(a, m):
		return "the new value of %s is out of the range that Farranest changes by itself"
	}
	return ""
}

func number(v any) (float64, bool) {
	switch v := v.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case string:
		f, err := strconv.ParseFloat(v, 64)
		return f, err == nil
	}
	return 0, false
}

func between(low, high float64) func(any, machineSize) bool {
	return func(v any, _ machineSize) bool {
		n, ok := number(v)
		return ok && n >= low && n <= high
	}
}

func cpuShare(v any, m machineSize) bool { return between(0.05, m.cpus)(v, m) }

var sizeText = regexp.MustCompile(`^(\d+(?:\.\d+)?)([bkmgt]?)(?:i?b)?$`)

func memorySize(v any, m machineSize) bool {
	n, ok := number(v)
	if s, _ := v.(string); !ok {
		p := sizeText.FindStringSubmatch(strings.ToLower(s))
		if p == nil {
			return false
		}
		n, _ = strconv.ParseFloat(p[1], 64)
		n *= float64(uint64(1) << (10 * max(0, slices.Index([]string{"b", "k", "m", "g", "t"}, p[2]))))
	}
	return n >= 6<<20 && n <= m.memory
}

func lasting(low, high time.Duration) func(any, machineSize) bool {
	return func(v any, _ machineSize) bool {
		s, _ := v.(string)
		d, err := time.ParseDuration(s)
		return err == nil && d >= low && d <= high
	}
}
