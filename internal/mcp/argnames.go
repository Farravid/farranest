package mcp

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// maxName is how much of a name fits on a card.
const maxName = 80

// argNames are the names of what the arguments point at with an id, by argument:
// a person reads "Camera", not 12. The names come from outside, so they go in one
// line and without quotes; what has no name, or cannot be read, is left out.
func (w *world) argNames(a args) map[string]string {
	out := map[string]string{}
	put := func(arg, name string) {
		if name != "" {
			out[arg] = name
		}
	}
	for arg := range a {
		switch arg {
		case "machineId", "checkFrom":
			put(arg, nameIn(w.machs(), a.num(arg)))
		case "monitorId", "monitorIds":
			ids := a.ints(arg)
			if arg == "monitorId" {
				ids = []int64{a.num(arg)}
			}
			var names []string
			known := false
			for _, id := range ids {
				n := w.monitorName(id)
				known = known || n != ""
				if n == "" {
					n = strconv.FormatInt(id, 10)
				}
				names = append(names, n)
			}
			if known {
				put(arg, strings.Join(names, ", "))
			}
		case "serviceId":
			var all []named
			for _, s := range append(append([]serviceRef{}, w.svcs()...), w.archivedSvcs()...) {
				all = append(all, named{s.ID, s.Name})
			}
			put(arg, nameIn(all, a.num(arg)))
		case "repoId":
			put(arg, w.nameOf("backups/repos", a.num(arg)))
		case "discoveredId":
			put(arg, w.nameOf("discovered", a.num(arg)))
		case "maintenanceId":
			put(arg, w.nameOf("maintenance", a.num(arg)))
		case "container", "target":
			put(arg, w.containerName(a.str(arg)))
		case "incident", "incidentId":
			var in struct{ MonitorName string }
			w.get("incidents/"+id(a, arg), &in)
			put(arg, withID(in.MonitorName, id(a, arg)))
		case "taskId", "jobId":
			from := map[string]string{"taskId": "tasks/", "jobId": "jobs/"}[arg]
			var t struct{ Title string }
			w.get(from+id(a, arg), &t)
			put(arg, oneLine(t.Title))
		case "agentId":
			var g struct{ Title string }
			w.get("agents/"+url.PathEscape(a.str(arg)), &g)
			put(arg, oneLine(g.Title))
		case "runId":
			var r struct {
				Name     string
				From, To struct{ Tag string }
			}
			w.get("updates/runs/"+id(a, arg), &r)
			if name := oneLine(r.Name); name != "" && r.From.Tag != "" && r.To.Tag != "" {
				put(arg, name+" · "+oneLine(r.From.Tag)+" → "+oneLine(r.To.Tag))
			} else {
				put(arg, name)
			}
		case "vmid":
			var px struct{ Guests []struct{ Ref, Name string } }
			w.get("proxmox", &px)
			for _, g := range px.Guests {
				if g.Ref == a.str("kind")+"/"+id(a, arg) {
					put(arg, withID(g.Name, id(a, arg)))
				}
			}
		case "mac":
			var d struct{ Name, Hostname string }
			w.get("devices/"+url.PathEscape(a.str(arg)), &d)
			if d.Name == "" {
				d.Name = d.Hostname
			}
			put(arg, withID(d.Name, a.str(arg)))
		case "runbookId":
			var l []struct{ ID, Name string }
			w.get("runbooks", &l)
			for _, r := range l {
				if r.ID == a.str(arg) {
					put(arg, oneLine(r.Name))
				}
			}
		case "ref":
			var l []struct{ Kind, Ref, Name, Machine string }
			w.get("ignored", &l)
			for _, n := range l {
				if n.Kind == a.str("kind") && n.Ref == a.str(arg) {
					put(arg, on(n.Name, n.Machine))
				}
			}
		case "auditId":
			e, _ := w.entry(id(a, arg))
			put(arg, oneLine(e.Summary))
		case "actionId":
			put(arg, oneLine(w.pilotTitle(a.num(arg))))
		}
	}
	return out
}

func (w *world) nameOf(path string, id int64) string {
	var l []named
	w.get(path, &l)
	return nameIn(l, id)
}

// monitorName tells apart those called the same by their type when it is enough: the
// web check of a service and its container are often both "jellyfin". The archived
// ones count too.
func (w *world) monitorName(id int64) string {
	if w.monitors == nil {
		w.monitors = []monitorRef{}
		w.get("monitors?all=1&state=any", &w.monitors)
	}
	var list []named
	types := map[int64]string{}
	for _, m := range w.monitors {
		list = append(list, named{m.ID, m.Name})
		types[m.ID] = m.Type
	}
	name := nameIn(list, id)
	for _, m := range w.monitors {
		if m.ID != id || oneLine(m.Name) == name {
			continue
		}
		if !slices.ContainsFunc(list, func(o named) bool { return o.ID != id && types[o.ID] == m.Type && sameName(o.Name, m.Name) }) {
			return on(m.Name, m.Type)
		}
	}
	return name
}

// containerName is "jellyfin · atlas", as the call will find it: "" for one that is
// not in the list, or on a machine whose name is not known.
func (w *world) containerName(ref string) string {
	keys := w.containerKeys(ref)
	if len(keys) != 1 {
		return ""
	}
	for _, c := range w.ctrs() {
		if m := nameIn(w.machs(), c.MachineID); key("container", c.ID) == keys[0] && m != "" {
			return on(c.Name, m)
		}
	}
	return ""
}

// nameIn is the name of one of the list, with its id when another one is called
// the same.
func nameIn(list []named, id int64) string {
	for _, n := range list {
		if n.ID != id {
			continue
		}
		for _, o := range list {
			if o.ID != id && sameName(o.Name, n.Name) {
				return withID(n.Name, strconv.FormatInt(id, 10))
			}
		}
		return oneLine(n.Name)
	}
	return ""
}

func withID(name, id string) string {
	if name = oneLine(name); name == "" {
		return ""
	}
	return name + " (" + oneLine(id) + ")"
}

func on(name, machine string) string {
	name, machine = oneLine(name), oneLine(machine)
	if name == "" || machine == "" {
		return name
	}
	return name + " · " + machine
}

// oneLine is a name that cannot pass for more of the card.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune("\"“”„‟«»", r) || unicode.Is(unicode.Cf, r): // Cf: what turns the text around or can't be seen
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > maxName {
		return strings.TrimSpace(string(r[:maxName])) + "…"
	}
	return string(r)
}
