package fleet

import (
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/uptime"
)

// Place says where the thing a monitor watches lives, so the uptime list can
// group monitors by app and by machine. Zero values mean "not known": an HTTP
// check of an outside site has no machine and no app.
type Place struct {
	MachineID int64  `json:"machineId,omitempty"`
	App       string `json:"app,omitempty"`
}

// MonitorPlaces finds the machine and app of each monitor: through the
// container it watches, or through the container of the service it checks.
// dockerRefs maps a docker service's id to its discovery ref
// ("project/service", or the container name without compose), which finds
// the container when no container monitor carries the service id.
func (f *Fleet) MonitorPlaces(views []uptime.View, dockerRefs map[int64]string) map[int64]Place {
	local := f.LocalID()
	cs := f.Containers(0)
	keys := map[string]int{}
	for _, c := range cs {
		keys[appKey(c)]++
	}
	apps := groupApps(keys)
	byMonitor, byService, byRef := map[int64]Place{}, map[int64]Place{}, map[string]Place{}
	for _, c := range cs {
		p := Place{MachineID: c.MachineID, App: apps[appKey(c)]}
		if c.Local {
			// Discovery only reads the hub's own Docker.
			byRef[c.Name] = p
			if c.ComposeProject != nil && c.ComposeService != nil {
				byRef[*c.ComposeProject+"/"+*c.ComposeService] = p
			}
		}
		if c.MonitorID != nil {
			byMonitor[*c.MonitorID] = p
		}
		if c.ServiceID != nil {
			byService[*c.ServiceID] = p
		}
	}
	out := make(map[int64]Place, len(views))
	for _, v := range views {
		if p, ok := byMonitor[v.ID]; ok {
			out[v.ID] = p
			continue
		}
		if v.ServiceID != nil {
			if p, ok := byService[*v.ServiceID]; ok {
				out[v.ID] = p
				continue
			}
			if p, ok := byRef[dockerRefs[*v.ServiceID]]; ok {
				out[v.ID] = p
				continue
			}
		}
		p := Place{MachineID: v.MachineID}
		if v.Type == "docker" {
			// The container is gone (a retired monitor): keep it next to its
			// siblings when the name says where it belonged.
			if p.MachineID == 0 {
				p.MachineID = local
			}
			p.App = v.Target
			if k := prefixKey(v.Target, keys); k != "" {
				p.App = apps[k]
			}
		}
		out[v.ID] = p
	}
	return out
}

// appKey is the app a container belongs to: the farranest.group label, else its
// compose project, else its own name.
func appKey(c ContainerView) string {
	if g := strings.TrimSpace(c.Labels["farranest.group"]); g != "" {
		return g
	}
	if c.ComposeProject != nil && *c.ComposeProject != "" {
		return *c.ComposeProject
	}
	return c.Name
}

// prefixKey returns the existing key that name extends ("gitea" for
// "gitea-runner"), or "".
func prefixKey(name string, keys map[string]int) string {
	best := ""
	for k := range keys {
		if len(k) > len(best) && len(name) > len(k) && strings.HasPrefix(name, k) && strings.ContainsRune("-_", rune(name[len(k)])) {
			best = k
		}
	}
	return best
}

func firstWord(s string) string {
	if i := strings.IndexAny(s, "-_"); i > 0 {
		return s[:i]
	}
	return s
}

// groupApps maps each app key (with its container count) to the group it is
// shown under. Compose projects already group most things; two cases they
// miss on a real homelab:
//   - one container per project, sharing a first word (ollama-cpu,
//     ollama-gpu, ollama-webui): they go under that word;
//   - a project named after another one plus a suffix (gitea-runner next to
//     gitea): it goes under the shorter one.
//
// Only single-container keys are merged by first word, so a multi-container
// project like stack-immich never swallows an unrelated stack-mongo.
func groupApps(keys map[string]int) map[string]string {
	out := make(map[string]string, len(keys))
	words := map[string][]string{}
	for k, n := range keys {
		out[k] = k
		if n == 1 {
			w := firstWord(k)
			words[w] = append(words[w], k)
		}
	}
	for w, ks := range words {
		if len(ks) < 2 || len(w) < 3 {
			continue
		}
		if n, ok := keys[w]; ok && n > 1 {
			continue // the parent rule below handles them
		}
		for _, k := range ks {
			out[k] = w
		}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		if out[k] != k {
			continue
		}
		if p := prefixKey(k, keys); p != "" {
			out[k] = out[p]
		}
	}
	return out
}
