package mcp

import (
	"fmt"
	"slices"
	"strings"
)

// Closest is the end of an error about a name that does not exist: the up to
// three names most like it, or nothing when none is.
func Closest(name string, names []string) string {
	return closestBy(name, names, func(n string) string { return n })
}

// longName is longer than any name there is.
const longName = 100

// brief is a name as an error repeats it: the caller may have sent a megabyte.
func brief(name string) string {
	if len(name) > longName {
		return strings.ToValidUTF8(name[:longName], "") + "…"
	}
	return name
}

// closestBy compares name with the part of each one that part gives.
func closestBy(name string, names []string, part func(string) string) string {
	if len(name) > longName { // comparing costs its length for each of them
		return ""
	}
	type match struct {
		name string
		far  int
	}
	words := split(name).words
	var found []match
	for _, n := range names {
		far := distance(strings.ToLower(name), strings.ToLower(part(n)))
		shared := slices.ContainsFunc(split(part(n)).words, func(w string) bool { return len(w) > 2 && slices.Contains(words, w) })
		if far <= max(2, len(name)/4) || shared {
			found = append(found, match{n, far})
		}
	}
	if len(found) == 0 {
		return ""
	}
	slices.SortStableFunc(found, func(a, b match) int { return a.far - b.far })
	var out []string
	for _, f := range found[:min(3, len(found))] {
		out = append(out, f.name)
	}
	return " Did you mean " + strings.Join(out, ", ") + "?"
}

// distance is how many letters to add, drop or change to go from a to b.
func distance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	row := make([]int, len(rb)+1)
	for j := range row {
		row[j] = j
	}
	for i, x := range ra {
		diagonal := row[0]
		row[0] = i + 1
		for j, y := range rb {
			change := diagonal
			if x != y {
				change++
			}
			diagonal = row[j+1]
			row[j+1] = min(change, row[j+1]+1, row[j]+1)
		}
	}
	return row[len(rb)]
}

// instead is the end of a "does not exist" about a container, a unit or a
// machine: those there are, as the caller has to write them.
func (w *world) instead(tool string, a args) string {
	for _, arg := range []string{"container", "target"} {
		if arg == "target" && tool != "run_runbook" { // an address, say
			continue
		}
		ref := a.str(arg)
		if ref == "" {
			continue
		}
		var ids []string
		for _, c := range w.ctrs() {
			if c.ID == ref { // the container exists: something else does not
				return ""
			}
			ids = append(ids, c.ID)
		}
		_, bare, ok := strings.Cut(ref, ":")
		if !ok {
			bare = ref
		}
		// Compared without the machine, which is often the part that is wrong.
		return closestBy(bare, ids, func(id string) string { _, n, _ := strings.Cut(id, ":"); return n })
	}
	if !a.has("machineId") {
		return ""
	}
	var machines []string
	for _, m := range w.machs() {
		if m.ID == a.num("machineId") {
			machines = nil
			break
		}
		machines = append(machines, fmt.Sprintf("%d (%s)", m.ID, m.Name))
	}
	if len(machines) > 0 {
		return " The machines are " + strings.Join(machines[:min(20, len(machines))], ", ") + "."
	}
	if unit := a.str("unit"); unit != "" {
		var units []struct{ Name string }
		w.get("machines/"+id(a, "machineId")+"/units", &units)
		var names []string
		for _, u := range units {
			names = append(names, u.Name)
		}
		return Closest(unit, names)
	}
	return ""
}
