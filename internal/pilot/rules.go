package pilot

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/farravid/farranest/internal/catalog"
)

// Icons, Groups and Classify live in package catalog; discovery uses them too.
var (
	Icons  = catalog.Icons
	Groups = catalog.Groups
)

func validGroup(g string) bool { return catalog.ValidGroup(g) }

// Classify finds an icon and a group for a service from its name and source
// reference. ok false when none matches.
func Classify(name, ref string) (icon, group string, ok bool) { return catalog.Classify(name, ref) }

var hostSuffix = regexp.MustCompile(`(?i)\.(local|lan|home|home\.arpa|internal|localdomain|fritz\.box|casa\.lan)$`)

// PrettyName turns a network name into a device name: "Sonos-Kitchen.local" →
// "Sonos Kitchen", "shellyplug-s-1230.local" → "Shellyplug S 1230".
func PrettyName(host string) string {
	h := strings.TrimSpace(host)
	for {
		n := hostSuffix.ReplaceAllString(h, "")
		if n == h {
			break
		}
		h = n
	}
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	words := strings.FieldsFunc(h, func(r rune) bool { return r == '-' || r == '_' || r == ' ' })
	for i, w := range words {
		rs := []rune(w)
		rs[0] = unicode.ToUpper(rs[0])
		words[i] = string(rs)
	}
	out := strings.Join(words, " ")
	if len([]rune(out)) > 40 {
		out = string([]rune(out)[:40])
	}
	return strings.TrimSpace(out)
}

var vendorNoise = regexp.MustCompile(`(?i)[,.]?\s+(inc|incorporated|ltd|limited|llc|gmbh|co|corp|corporation|b\.?v|eood|s\.?a|ag|oy|kk|trading|technologies|technology|electronics|international|computer|computersysteme|audiovisuelles)\b.*$`)

// virtualCard matches the makers whose network cards are those of a virtual
// machine or container (Proxmox, VMware, VirtualBox, Xen): they say what runs
// it, not what it is.
var virtualCard = regexp.MustCompile(`(?i)^(proxmox server|vmware|pcs systemtechnik|xensource)\b`)

// VendorName is a device name from its maker and the last part of its IP,
// for devices that don't say their own name: "Espressif Inc.", 192.168.1.48 →
// "Espressif 48".
func VendorName(vendor, ip string) string {
	v := strings.TrimSpace(vendorNoise.ReplaceAllString(vendor, ""))
	if v == "" {
		return ""
	}
	if f := strings.Fields(v); len(f) > 2 {
		v = strings.Join(f[:2], " ")
	}
	if i := strings.LastIndexByte(ip, '.'); i >= 0 && i < len(ip)-1 {
		v += " " + ip[i+1:]
	}
	return v
}

// percentMetrics are threshold metrics measured in %, with the highest limit
// they are raised to; the others (temperatures) get a longer window instead. A
// machine is already unusable well before its memory pressure reaches 95 %.
var percentMetrics = map[string]float64{"cpu": 95, "mem": 95, "swap": 95, "memPressure": 30, "disk": 95, "gpuMem": 95, "gpu": 95}

// Tune is the change thresholds.tune makes to a noisy monitor.
type Tune struct {
	Field  string  `json:"field"` // above | window | retries
	From   float64 `json:"from"`
	To     float64 `json:"to"`
	Reason string  `json:"-"`
}

// TuneFor proposes the next, looser setting for a monitor that gave false
// alarms, or ok false when it is already at the limit.
func TuneFor(typ, metric string, above float64, window, retries int) (Tune, bool) {
	if typ == "smart" || typ == "job" || typ == "units" || typ == "proxies" { // what a disk, a backup or systemd says about itself is not loosened
		return Tune{}, false
	}
	if typ == "threshold" {
		if limit := percentMetrics[metric]; limit > 0 {
			if above >= limit {
				return Tune{}, false
			}
			to := min(above+5, limit)
			return Tune{Field: "above", From: above, To: to, Reason: fmt.Sprintf("raise the limit from %g %% to %g %%", above, to)}, true
		}
		if window <= 0 {
			window = 5
		}
		if window >= 30 {
			return Tune{}, false
		}
		to := window * 2
		if to > 30 {
			to = 30
		}
		return Tune{Field: "window", From: float64(window), To: float64(to), Reason: fmt.Sprintf("average over %d min instead of %d", to, window)}, true
	}
	if retries >= 5 {
		return Tune{}, false
	}
	return Tune{Field: "retries", From: float64(retries), To: float64(retries + 1), Reason: fmt.Sprintf("wait for %d failures in a row instead of %d", retries+1, max(retries, 1))}, true
}

// Incident is what the rules need of one.
type Incident struct {
	ID           int64      `json:"id"`
	MonitorID    int64      `json:"monitorId"`
	MonitorName  string     `json:"monitorName"`
	StartedAt    time.Time  `json:"startedAt"`
	EndedAt      *time.Time `json:"endedAt"`
	SuppressedBy *int64     `json:"suppressedBy"`
	Remediations []struct {
		Action string `json:"action"`
	} `json:"remediations"`
}

// FalseAlarms counts the incidents of a monitor since a moment that lasted
// under 10 minutes and ended without anyone doing anything: alerts nobody
// needed.
func FalseAlarms(list []Incident, monitorID int64, since time.Time) int {
	n := 0
	for _, in := range list {
		if in.MonitorID != monitorID || in.EndedAt == nil || in.StartedAt.Before(since) || in.SuppressedBy != nil || len(in.Remediations) > 0 {
			continue
		}
		if in.EndedAt.Sub(in.StartedAt) < 10*time.Minute {
			n++
		}
	}
	return n
}

// GoneAfter is how long something stays missing from its source (a container
// Docker no longer has, a route the proxy no longer has) before the pilot
// archives it. Removing an app should take it off Farranest about as fast as
// adding one puts it there. The margin
// only covers a recreate: docker compose up after a pull removes the
// container for seconds, and its monitor (checked every 60 s) has to see it
// back before the pilot looks again. Longer absences are archived and come
// back on their own (RestoreReturned).
const GoneAfter = 2 * time.Minute

// Gone says something missing since firstMissing has been gone long enough
// to archive.
func Gone(firstMissing, now time.Time) bool { return now.Sub(firstMissing) >= GoneAfter }
