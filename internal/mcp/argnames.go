package mcp

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// maxName is how much of a name fits on a card.
const maxName = 80

// called is something an argument can point at: the name comes from outside, and
// place is what else tells it apart, such as its machine or its type.
type called struct{ id, name, place string }

// nameForm is how much the card says of a thing, at least.
type nameForm int

const (
	byName nameForm = iota
	byPlace
	byID // for what is read alone, with nothing to compare it with
	// ownText is a sentence of Farranest's. It keeps the quotes and says the number in
	// words, so that it is shown in the reader's language (l10n).
	ownText
)

// argNaming says how the card names what an argument points at.
type argNaming struct {
	least nameForm
	// things are all those it can be, or that one alone when least is byID or ownText.
	things func(w *world, a args, arg string) []called
	id     func(w *world, a args, arg string) string // nil: the argument itself
}

// argNamings has every argument that is an id. A new one only says what it can be: what
// the card shows is chosen by labels.of, the same way for all.
var argNamings = map[string]argNaming{
	"machineId":     {things: machineThings},
	"checkFrom":     {things: machineThings},
	"monitorId":     {things: monitorThings},
	"monitorIds":    {things: monitorThings},
	"serviceId":     {things: serviceThings},
	"repoId":        {things: listed("backups/repos")},
	"discoveredId":  {things: listed("discovered")},
	"maintenanceId": {things: listed("maintenance")},
	"runbookId":     {things: listed("runbooks")},
	"agentId":       {things: listed("agents")},
	"taskId":        {things: listed("tasks"), least: byPlace},
	"jobId":         {things: listed("jobs"), least: byPlace},
	"container":     {things: containerThings, least: byPlace, id: (*world).containerArg},
	"target":        {things: containerThings, least: byPlace, id: (*world).containerArg},
	"ref":           {things: ignoredThings, least: byPlace},
	"incident":      {things: incidentThing, least: byID},
	"incidentId":    {things: incidentThing, least: byID},
	"runId":         {things: runThing, least: byID},
	"vmid":          {things: guestThing, least: byID},
	"mac":           {things: deviceThing, least: byID},
	"auditId":       {things: auditThing, least: ownText},
	"actionId":      {things: pilotThing, least: ownText},
}

// argNames are the names of what the arguments point at with an id, by argument:
// a person reads "Camera", not 12. What has no name, or cannot be read, is left out.
func (w *world) argNames(a args) map[string]string {
	out := map[string]string{}
	for arg := range a {
		n, ok := argNamings[arg]
		if !ok {
			continue
		}
		if arg == "monitorIds" {
			var names []string
			known := false
			things := n.things(w, a, arg)
			for i := range things {
				things[i].name = commas.ReplaceAllString(things[i].name, " ") // one name must not look like two
			}
			l := newLabels(things, n.least)
			for _, id := range a.ints(arg) {
				s := strconv.FormatInt(id, 10)
				name := l.of(s)
				known = known || name != ""
				if name == "" {
					name = s
				}
				names = append(names, name)
			}
			if known {
				out[arg] = strings.Join(names, ", ")
			}
			continue
		}
		id := argID(a, arg)
		if n.id != nil {
			id = n.id(w, a, arg)
		}
		if name := newLabels(n.things(w, a, arg), n.least).of(id); name != "" {
			out[arg] = name
		}
	}
	return out
}

func argID(a args, arg string) string {
	if s := a.str(arg); s != "" {
		return s
	}
	return id(a, arg)
}

var (
	commas = regexp.MustCompile(`[,\x{201A}\x{060C}\x{3001}\x{FE10}\x{FE50}\x{FF0C}]`)
	number = regexp.MustCompile(`^\d+$`)
)

// labels are the names of a list of things as the card shows them.
type labels struct {
	least  nameForm
	things []called
	// owner is whose each text is, by how it looks: "" when it is of more than one.
	owner map[string]string
}

func newLabels(things []called, least nameForm) labels {
	l := labels{least, things, map[string]string{}}
	for _, t := range things {
		for _, f := range t.forms(least) {
			k := look(f)
			if o, ok := l.owner[k]; ok && o != t.id {
				l.owner[k] = ""
			} else {
				l.owner[k] = t.id
			}
		}
	}
	return l
}

// of is the shortest name of a thing that no other could pass for, and "" when it has
// none. What is compared is what is shown: already clean and cut, whatever is said of the others.
func (l labels) of(id string) string {
	for _, t := range l.things {
		if t.id != id {
			continue
		}
		forms := t.forms(l.least)
		for _, f := range forms {
			// A number alone is an id without a name.
			if l.owner[look(f)] == id && !number.MatchString(look(f)) {
				return f
			}
		}
		if len(forms) > 0 {
			return forms[len(forms)-1]
		}
	}
	return ""
}

// forms are the ways to call it, each one longer. The last has its id.
func (t called) forms(least nameForm) []string {
	if least == ownText {
		if s := clean(t.name, 2*maxName); s != "" {
			return []string{fmt.Sprintf("%s (number %s)", s, t.id)}
		}
		return nil
	}
	name, place := oneLine(t.name), oneLine(t.place)
	if name == "" {
		return nil
	}
	forms := []string{name}
	if place != "" {
		forms = append(forms, name+" · "+place)
	}
	forms = append(forms, forms[len(forms)-1]+" ("+oneLine(t.id)+")")
	switch {
	case least == byID:
		return forms[len(forms)-1:]
	case least == byPlace:
		return forms[1:]
	}
	return forms
}

// look is what a person sees of a text at a glance: its words, without accents, marks or signs.
func look(s string) string {
	return strings.Join(slices.DeleteFunc(split(norm.NFKC.String(s)).plain, func(p string) bool {
		return !strings.ContainsFunc(p, func(r rune) bool { return !unicode.IsMark(r) })
	}), " ")
}

// oneLine is a name that cannot pass for more of the card.
func oneLine(s string) string { return clean(quoteMarks.ReplaceAllString(s, ""), maxName) }

var quoteMarks = regexp.MustCompile(`["“”„‟«»]`)

func clean(s string, most int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r), r == '\u2800': // a braille letter without dots
			return ' '
		case unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point): // what turns the text around or can't be seen
			return -1
		}
		return r
	}, s)
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > most {
		return strings.TrimSpace(string(r[:most])) + "…"
	}
	return string(r)
}

// --- what each argument can be ---

// listed reads a list of the API whose entries have an id, a name or title and, some
// of them, a machine.
func listed(path string) func(*world, args, string) []called {
	return func(w *world, _ args, _ string) (out []called) {
		var l []struct {
			ID                       any
			Name, Title, MachineName string
		}
		w.get(path, &l)
		for _, x := range l {
			t := called{name: x.Title, place: x.MachineName}
			if t.name == "" { // a task has both, and its name is that of its unit
				t.name = x.Name
			}
			switch v := x.ID.(type) {
			case string:
				t.id = v
			case float64:
				t.id = strconv.FormatInt(int64(v), 10)
			}
			out = append(out, t)
		}
		return out
	}
}

func machineThings(w *world, _ args, _ string) (out []called) {
	for _, m := range w.machs() {
		out = append(out, called{id: strconv.FormatInt(m.ID, 10), name: m.Name})
	}
	return out
}

// monitorThings: by their type, because the web check of a service and its container
// are often both "jellyfin". The archived ones count too.
func monitorThings(w *world, _ args, _ string) (out []called) {
	if w.monitors == nil {
		w.monitors = []monitorRef{}
		w.get("monitors?all=1&state=any", &w.monitors)
	}
	for _, m := range w.monitors {
		out = append(out, called{strconv.FormatInt(m.ID, 10), m.Name, m.Type})
	}
	return out
}

func serviceThings(w *world, _ args, _ string) (out []called) {
	for _, s := range slices.Concat(w.svcs(), w.archivedSvcs()) {
		out = append(out, called{id: strconv.FormatInt(s.ID, 10), name: s.Name})
	}
	return out
}

func (w *world) machineName(id int64) string {
	for _, m := range w.machs() {
		if m.ID == id {
			return m.Name
		}
	}
	return ""
}

// containerThings leaves out those on a machine whose name is not known.
func containerThings(w *world, _ args, _ string) (out []called) {
	for _, c := range w.ctrs() {
		if m := w.machineName(c.MachineID); m != "" {
			out = append(out, called{c.ID, c.Name, m})
		}
	}
	return out
}

// containerArg is the full id of the container an argument means: "" when it is none that
// Farranest knows, or more than one. The target of a monitor is an address.
func (w *world) containerArg(a args, arg string) string {
	if arg == "target" && !a.has("runbookId") {
		return ""
	}
	id := ""
	for _, c := range w.ctrs() {
		if c.ID == a.str(arg) || strings.EqualFold(c.Name, a.str(arg)) {
			if id != "" {
				return ""
			}
			id = c.ID
		}
	}
	return id
}

// exact are the containers of the call with their machine. By its name alone the call would
// look for it only on the machine Farranest runs on, whatever the card says.
func (w *world) exact(a args) map[string]any {
	out := map[string]any{}
	for _, arg := range []string{"container", "target"} {
		if a.str(arg) == "" {
			continue
		}
		if id := w.containerArg(a, arg); id != "" && id != a.str(arg) {
			out[arg] = id
		}
	}
	return out
}

func ignoredThings(w *world, a args, _ string) (out []called) {
	var l []struct{ Kind, Ref, Name, Machine string }
	w.get("ignored", &l)
	for _, n := range l {
		if n.Kind == a.str("kind") {
			out = append(out, called{n.Ref, n.Name, n.Machine})
		}
	}
	return out
}

func incidentThing(w *world, a args, arg string) []called {
	var in struct{ MonitorName string }
	w.get("incidents/"+id(a, arg), &in)
	return []called{{id: id(a, arg), name: in.MonitorName}}
}

func runThing(w *world, a args, arg string) []called {
	var r struct {
		Name, ContainerID string
		From, To          struct{ Tag string }
	}
	w.get("updates/runs/"+id(a, arg), &r)
	machine, _, _ := strings.Cut(r.ContainerID, ":")
	m, _ := strconv.ParseInt(machine, 10, 64)
	t := called{id(a, arg), r.Name, w.machineName(m)}
	if r.From.Tag != "" && r.To.Tag != "" {
		if t.place != "" {
			t.place += " · "
		}
		t.place += r.From.Tag + " → " + r.To.Tag
	}
	return []called{t}
}

func guestThing(w *world, a args, arg string) (out []called) {
	var px struct{ Guests []struct{ Ref, Name string } }
	w.get("proxmox", &px)
	for _, g := range px.Guests {
		if g.Ref == a.str("kind")+"/"+id(a, arg) {
			out = append(out, called{id: id(a, arg), name: g.Name})
		}
	}
	return out
}

func deviceThing(w *world, a args, arg string) []called {
	var d struct{ Name, Hostname string }
	w.get("devices/"+url.PathEscape(a.str(arg)), &d)
	if d.Name == "" {
		d.Name = d.Hostname
	}
	return []called{{id: a.str(arg), name: d.Name}}
}

func auditThing(w *world, a args, arg string) []called {
	e, _ := w.entry(id(a, arg))
	return []called{{id: id(a, arg), name: e.Summary}}
}

func pilotThing(w *world, a args, arg string) []called {
	return []called{{id: id(a, arg), name: w.pilotTitle(a.num(arg))}}
}
