package diagrams

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Coverage: the deterministic check that no app of the homelab is left out
// of the diagrams. A model cannot be trusted to draw everything (an app can
// end up only in a node's hidden `explanation`), so the hub compares the
// facts with the text a person can read on the
// diagrams: the label, sublabel and tag of every node.

// ignored are containers no diagram has to draw: Farranest's own pieces
// (hub, scanner, archify, socket proxies) and read-only Docker socket proxies,
// which are plumbing of the apps that ask for them.
func ignored(project, name string) bool {
	switch {
	case project == "farranest" || strings.HasPrefix(name, "farranest"):
		return true
	case strings.Contains(name, "socket-proxy"):
		return true
	}
	return false
}

// infra are images that are never an app by themselves: they belong to the
// app of the project they run in.
var infra = map[string]bool{"postgres": true, "postgis": true, "redis": true, "valkey": true, "mariadb": true, "mysql": true, "mongo": true,
	"memcached": true, "rabbitmq": true, "meilisearch": true, "chrome": true, "chromium": true, "tika": true, "gotenberg": true, "pgvector": true}

func isInfra(image string) bool {
	img := imageName(image)
	img = img[strings.LastIndexByte(img, '/')+1:]
	if infra[img] {
		return true
	}
	for k := range infra {
		if strings.Contains(img, k) {
			return true
		}
	}
	return false
}

// App is something a person would call an app: a container on its own, or
// the family of containers of one app (photos-server, photos-postgres…).
type App struct {
	Key      string // what a diagram must name
	Machines []string
	// Members are its containers ("machine/name|project|via|image"): what
	// says whether the app changed.
	Members []string
}

func norm(s string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s))
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

// stem is a compose project's name without a trailing number.
func stem(project string) string {
	return strings.TrimRight(project, "0123456789-_")
}

// Apps lists the apps in the (cleaned) facts. A project with one container
// is that container. In a project with several, the containers whose name
// starts with the project's stem or with another container's name are one
// app (wiki-socat is wiki); databases and caches of the project join its
// app; every other container is an app of its own (a "media" project can
// hold a media server, a downloader and a VPN client, which have nothing
// to do with each other).
func Apps(f Facts) []App {
	byKey := map[string]*App{}
	add := func(key, machine string, c Container) {
		k := norm(key)
		if k == "" {
			return
		}
		a := byKey[k]
		if a == nil {
			a = &App{Key: key}
			byKey[k] = a
		}
		a.Members = append(a.Members, fmt.Sprintf("%s/%s|%s|%s|%s", machine, c.Name, c.Project, c.Via, imageName(c.Image)))
		for _, m := range a.Machines {
			if m == machine {
				return
			}
		}
		a.Machines = append(a.Machines, machine)
	}
	for _, m := range f.Machines {
		// A native service with open ports is an app of its own.
		for _, u := range m.Units {
			add(u.Name, m.Name, Container{Name: u.Name, Image: "unit"})
		}
		projects := map[string][]Container{}
		for _, c := range m.Containers {
			if ignored(c.Project, c.Name) {
				continue
			}
			projects[c.Project] = append(projects[c.Project], c)
		}
		for p, cs := range projects {
			if p == "" || len(cs) == 1 {
				for _, c := range cs {
					add(c.Name, m.Name, c)
				}
				continue
			}
			st := stem(p)
			ns := norm(st)
			hasStem := false
			if len(ns) >= 3 {
				for _, c := range cs {
					if strings.HasPrefix(norm(c.Name), ns) {
						hasStem = true
					}
				}
			}
			for _, c := range cs {
				n := norm(c.Name)
				owner := c.Name
				// The shortest other name this one starts with.
				for _, d := range cs {
					if d.Name != c.Name && len(norm(d.Name)) < len(n) && strings.HasPrefix(n, norm(d.Name)) && (owner == c.Name || len(d.Name) < len(owner)) {
						owner = d.Name
					}
				}
				switch {
				case owner != c.Name:
					add(owner, m.Name, c)
				case hasStem && strings.HasPrefix(n, ns):
					add(st, m.Name, c)
				case hasStem && isInfra(c.Image):
					add(st, m.Name, c)
				default:
					add(c.Name, m.Name, c)
				}
			}
		}
	}
	out := make([]App, 0, len(byKey))
	for _, a := range byKey {
		sort.Strings(a.Machines)
		sort.Strings(a.Members)
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// weak words of a name that don't identify the app.
var weak = map[string]bool{"lan": true, "home": true, "server": true, "app": true, "web": true}

// nameIn says whether the name of an app appears in a node's text (already
// lowercased and split in words): as a run of words that start the same
// (photos → "Photos Server"), the words joined (home-assistant → "Home
// Assistant", "homeassistant") or all its meaningful words.
func nameIn(key string, nodeWords []string) bool {
	k := norm(key)
	joined := strings.Join(nodeWords, "")
	if len(k) >= 8 && strings.Contains(joined, k) {
		return true
	}
	var need []string
	for _, w := range words(key) {
		if len(w) >= 3 && !weak[w] {
			need = append(need, w)
		}
	}
	if len(need) == 0 {
		need = []string{k}
	}
	for _, w := range need {
		found := false
		for _, nw := range nodeWords {
			if strings.HasPrefix(nw, w) || len(w) >= 6 && strings.Contains(nw, w) {
				found = true
				break
			}
		}
		if !found {
			// "home-assistant" may be one word in the node.
			if len(k) < 6 || !strings.Contains(joined, k) {
				return false
			}
			return true
		}
	}
	return true
}

// Visible is the text a person reads on the diagrams, one entry per node:
// its label, sublabel, tag and title (and the same of frames and stages).
// The hidden explanation, the cards, the legend and the connections' labels
// don't count.
func Visible(files map[string][]byte) []string {
	var out []string
	for name, b := range files {
		if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".story.json") {
			continue
		}
		var doc any
		if json.Unmarshal(b, &doc) != nil {
			continue
		}
		walkVisible(doc, &out)
	}
	sort.Strings(out)
	return out
}

var skipKeys = map[string]bool{"explanation": true, "cards": true, "meta": true, "connections": true, "flows": true, "story": true}

func walkVisible(v any, out *[]string) {
	switch t := v.(type) {
	case map[string]any:
		var parts []string
		for _, k := range []string{"label", "sublabel", "tag", "title"} {
			if s, ok := t[k].(string); ok && s != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			*out = append(*out, strings.Join(parts, " "))
		}
		for k, c := range t {
			if !skipKeys[k] {
				walkVisible(c, out)
			}
		}
	case []any:
		for _, c := range t {
			walkVisible(c, out)
		}
	}
}

func wordSets(texts []string) [][]string {
	var ws [][]string
	for _, t := range texts {
		ws = append(ws, words(t))
	}
	return ws
}

func covered(key string, ws [][]string) bool {
	for _, w := range ws {
		if nameIn(key, w) {
			return true
		}
	}
	return false
}

// Missing lists what the facts have and no text of the diagrams names:
// apps, and the routes of the proxy that no named app explains. texts is
// Visible of the diagrams that would be in force.
func Missing(f Facts, texts []string) []string {
	apps, routes := uncovered(f, texts)
	var out []string
	for _, a := range apps {
		out = append(out, fmt.Sprintf("app %q (%s)", a.Key, strings.Join(a.Machines, ", ")))
	}
	for _, h := range routes {
		out = append(out, fmt.Sprintf("route %q (its name %q or its host in the text of a node)", h, strings.SplitN(h, ".", 2)[0]))
	}
	return out
}

// uncovered are the apps and the route hosts Missing lists.
func uncovered(f Facts, texts []string) (missing []App, hosts []string) {
	ws := wordSets(texts)
	apps := Apps(f)
	for _, a := range apps {
		if !covered(a.Key, ws) {
			missing = append(missing, a)
		}
	}
	// The app a route belongs to: its target's container, or its name.
	appOf := map[string]string{}
	for _, m := range f.Machines {
		for _, u := range m.Units {
			appOf[strings.ToLower(u.Name)] = norm(u.Name)
		}
		for _, c := range m.Containers {
			for _, a := range apps {
				if strings.HasPrefix(norm(c.Name), norm(a.Key)) {
					appOf[strings.ToLower(c.Name)] = norm(a.Key)
				}
			}
		}
	}
	for _, r := range f.Routes {
		if r.Target == "" {
			continue // unknown destination: it is in the Unconfirmed card
		}
		label := strings.SplitN(r.Host, ".", 2)[0]
		if _, name, ok := strings.Cut(r.Target, "/"); ok {
			if _, ok := appOf[strings.ToLower(name)]; ok {
				continue // the app's own node says it
			}
		}
		if routeNamesApp(label, apps) || routeNamed(r.Host, label, ws) {
			continue
		}
		hosts = append(hosts, r.Host)
	}
	return missing, hosts
}

func routeNamesApp(label string, apps []App) bool {
	l := norm(label)
	for _, a := range apps {
		k := norm(a.Key)
		if l == k || len(l) >= 5 && len(k) >= 5 && (strings.Contains(k, l) || strings.Contains(l, k)) {
			return true
		}
	}
	return false
}

func routeNamed(host, label string, ws [][]string) bool {
	l := strings.ToLower(label)
	h := strings.ToLower(host)
	for _, w := range ws {
		joined := strings.Join(w, "")
		for _, x := range w {
			if x == l {
				return true
			}
		}
		if len(l) >= 5 && strings.Contains(joined, norm(l)) || strings.Contains(joined, norm(h)) {
			return true
		}
	}
	return false
}

// Stale lists the nodes that still name an app that left the homelab since
// prev. Only a warning for the model: a node may name it for good reasons.
func Stale(prev *Facts, f Facts, texts []string) []string {
	if prev == nil {
		return nil
	}
	now := map[string]bool{}
	for _, a := range Apps(f) {
		now[norm(a.Key)] = true
	}
	var out []string
	for _, a := range Apps(*prev) {
		if now[norm(a.Key)] {
			continue
		}
		for _, t := range texts {
			if nameIn(a.Key, words(t)) {
				out = append(out, fmt.Sprintf("%q names %q, which is no longer in the homelab", t, a.Key))
				break
			}
		}
	}
	return out
}
