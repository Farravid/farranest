package diagrams

import (
	"fmt"
	"strings"
)

// Affected says which diagrams a change from prev to f touches, and why,
// without asking the AI, so only those are redrawn (and sent to the model).
//
//   - With no previous facts, or a new language: all of them.
//   - A change that belongs to the whole homelab (router, LAN, proxy): the
//     overview.
//   - A route: the overview and the proxy's machine, which say how many there
//     are, and the machine it ends on.
//   - A change on a machine: its diagram; and the overview too, unless only
//     details changed (ports, image, dependencies) of containers and
//     services that were there and still are in the same project.
//   - A diagram the agent added: when its visible text names something
//     that changed, or a job or backup store of a machine whose jobs or
//     stores changed. Jobs and stores touch no diagram of the rules: the
//     rules don't draw them.
//   - A diagram of the rules that does not exist yet: new.
func Affected(f Facts, prev *Facts, langChanged bool, specs map[string]Spec, cur map[string]Diagram) map[string]string {
	out := map[string]string{}
	if prev == nil || langChanged {
		why := "first generation"
		if prev != nil {
			why = "language changed"
		}
		for n := range specs {
			out[n] = why
		}
		for n := range cur {
			if _, ok := specs[n]; ok || !isRulesName(n) {
				out[n] = why
			}
		}
		return out
	}
	for n := range specs {
		if _, ok := cur[n]; !ok {
			out[n] = "new"
		}
	}
	added, removed := f.Diff(*prev)
	if len(added)+len(removed) == 0 {
		return out
	}
	// What each side has, by machine/name|project, to tell a detail from an
	// arrival or a departure.
	present := func(ff Facts) map[string]bool {
		m := map[string]bool{}
		for _, mm := range ff.Machines {
			for _, c := range mm.Containers {
				m[mm.Slug+"/"+c.Name+"|"+c.Project] = true
			}
			for _, u := range mm.Units {
				m[mm.Slug+"/"+u.Name+"|unit"] = true
			}
		}
		return m
	}
	was, now := present(*prev), present(f)
	var names []string
	jobsOn := map[string]bool{} // machines whose jobs or stores changed
	mark := func(n, why string) {
		if _, ok := out[n]; !ok {
			out[n] = why
		}
	}
	machine := func(slug, why string) {
		md := MachineDiagram(slug)
		_, drawn := specs[md]
		if _, ok := cur[md]; ok || drawn {
			mark(md, why)
		}
	}
	for _, l := range append(append([]string{}, added...), removed...) {
		parts := strings.Split(l, "|")
		if len(parts) < 3 {
			continue
		}
		scope, kind, name := parts[0], parts[1], parts[2]
		if kind == "job" || kind == "store" {
			jobsOn[scope] = true
			continue
		}
		if kind == "route" && len(parts) > 3 {
			for _, ff := range []Facts{*prev, f} {
				if ff.Proxy != nil {
					machine(ff.Proxy.Machine, "route "+name+" changed")
				}
			}
			if slug, ok := strings.CutPrefix(parts[3], "machine:"); ok {
				machine(slug, "route "+name+" changed")
			}
		}
		if scope == "*" {
			mark(Overview, kind+" changed")
			continue
		}
		machine(scope, fmt.Sprintf("%s %s changed", kind, name))
		switch kind {
		case "container", "unit":
			names = append(names, name)
			key := scope + "/" + name + "|unit"
			if kind == "container" && len(parts) > 4 {
				key = scope + "/" + name + "|" + parts[4]
			}
			if !(was[key] && now[key]) {
				mark(Overview, fmt.Sprintf("%s %s added or removed", kind, name))
			}
		default:
			mark(Overview, kind+" "+name+" changed")
		}
	}
	for _, ff := range []Facts{*prev, f} {
		for _, j := range ff.Jobs {
			if jobsOn[j.Machine] {
				names = append(names, j.Name)
			}
		}
		for _, st := range ff.Stores {
			if jobsOn[st.Machine] {
				names = append(names, st.Name)
			}
		}
	}
	for n, d := range cur {
		if isRulesName(n) {
			continue
		}
		texts := Visible(map[string][]byte{n + "." + d.Type + ".json": []byte(d.IR)})
		ws := wordSets(texts)
		for _, name := range names {
			if covered(name, ws) {
				mark(n, "names "+name)
				break
			}
		}
	}
	return out
}
