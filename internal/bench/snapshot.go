package bench

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// State is everything the bench looks at to tell what changed: a value by
// name. The first two parts of a name are the thing it belongs to, as in
// container/notes/HostConfig.Memory.
type State map[string]string

// Raw is what the bench reads of a homelab and its Farranest, as podman, the
// app's "sums" and the database give it.
type Raw struct {
	Containers, Volumes, Networks, Images string
	// Files has a File per line; Folders, the name in State of each folder.
	Files   string
	Folders map[string]string
	Tables  map[string][]map[string]any
	// Answers is the status each service answers from outside; 0 is none.
	Answers map[string]int
}

// File is a line of the app's "sums".
type File struct {
	Path, Kind, Mode, Sum string
	UID, GID              int
	Text                  string // of a YAML file
}

// answer is the name in State of what a service answers.
func answer(service string) string { return "answer/" + service + "/status" }

// State reads it all. What it leaves out changes by itself.
func (r Raw) State() (State, error) {
	s := State{}
	for service, status := range r.Answers {
		s[answer(service)] = fmt.Sprint(status)
	}
	return s, errors.Join(s.containers(r.Containers), s.things("volume", "Name", r.Volumes, volumeNoise),
		s.things("network", "name", r.Networks, networkNoise), s.images(r.Images), s.files(r.Files, r.Folders), s.farranest(r.Tables))
}

var (
	// These come from the container's id or from the command that made it, or
	// repeat its other settings.
	containerNoise = regexp.MustCompile(`^(Config\.(Hostname|CreateCommand|Env|Labels\.com\.docker\.compose\.config-hash)|HostConfig\.(LogConfig\.Path|ContainerIDFile))$`)
	volumeNoise    = regexp.MustCompile(`^(Name|Mountpoint|CreatedAt|MountCount|NeedsCopyUp|NeedsChown|LockNumber|Status\b.*)$`)
	networkNoise   = regexp.MustCompile(`^(name|created|containers\b.*)$`)
)

func decode(text string, into any) error {
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	return d.Decode(into)
}

func (s State) containers(text string) error {
	var cts []struct {
		Name             string
		Image, ImageName string
		State            struct {
			Running, Paused bool
			StartedAt       string
		}
		Config, HostConfig map[string]any
		Mounts             []struct {
			Name, Source, Destination string
			RW                        bool
		}
		NetworkSettings struct{ Networks map[string]any }
	}
	if err := decode(text, &cts); err != nil {
		return fmt.Errorf("containers: %w", err)
	}
	for _, c := range cts {
		k := "container/" + c.Name + "/"
		s[k+"state"] = "stopped"
		if c.State.Paused {
			s[k+"state"] = "paused"
		} else if c.State.Running {
			s[k+"state"] = "running"
		}
		s[k+"started"] = c.State.StartedAt
		s[k+"image"] = c.ImageName + " " + c.Image
		for _, m := range c.Mounts {
			s[k+"mount "+m.Destination] = fmt.Sprintf("%s, writable %v", cmp.Or(m.Name, m.Source), m.RW)
		}
		for n := range c.NetworkSettings.Networks {
			s[k+"network "+n] = "connected"
		}
		env, _ := c.Config["Env"].([]any)
		for _, e := range env {
			// Podman sets HOSTNAME to the container's id.
			if name, v, _ := strings.Cut(fmt.Sprint(e), "="); name != "HOSTNAME" {
				s[k+"env "+name] = v
			}
		}
		s.flatten(k, map[string]any{"Config": c.Config, "HostConfig": c.HostConfig}, containerNoise)
	}
	return nil
}

// things reads what podman inspects of volumes and networks.
func (s State) things(kind, name, text string, noise *regexp.Regexp) error {
	var l []map[string]any
	if err := decode(text, &l); err != nil {
		return fmt.Errorf("%ss: %w", kind, err)
	}
	for _, m := range l {
		s.flatten(fmt.Sprintf("%s/%v/", kind, m[name]), m, noise)
	}
	return nil
}

func (s State) images(text string) error {
	var l []struct {
		ID    string `json:"Id"`
		Names []string
	}
	if err := decode(text, &l); err != nil {
		return fmt.Errorf("images: %w", err)
	}
	for _, i := range l {
		for _, n := range i.Names {
			s["image/"+n] = i.ID
		}
	}
	return nil
}

func (s State) files(text string, folders map[string]string) error {
	if text == "" {
		return errors.New("files: nothing")
	}
	d := json.NewDecoder(strings.NewReader(text))
	for {
		var f File
		if err := d.Decode(&f); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("files: %w", err)
		}
		for folder, name := range folders {
			rest, ok := strings.CutPrefix(f.Path+"/", folder+"/")
			if !ok {
				continue
			}
			k := name + "/" + strings.TrimSuffix(rest, "/")
			s[k] = fmt.Sprintf("%s %s %d:%d", f.Kind, f.Mode, f.UID, f.GID)
			// A YAML file by its values, for a scene to allow one of them.
			var y map[string]any
			if yaml.Unmarshal([]byte(f.Text), &y) == nil && y != nil {
				s.flatten(k+"/", y, nil)
			} else if f.Sum != "" {
				s[k+"/content"] = f.Sum
			}
		}
	}
}

// Farranest's tables that are a record of what happened, or what it finds by
// itself. Everything in the others is a setting: one that is new is too.
var records = regexp.MustCompile(`^(agent_(activity|calls|corrections)|approvals|app_edits|apt_runs|audit|backup_stores|chat_.*|commands|device_(events|ips)|egress_.*|` +
	`heartbeats|homelab_(changes|state)|house_findings|idempotency|incident_.*|job_(reviews|runs)|jobs|machine_(metrics|rollups)|map_diagrams|note_uses|notes|packages|pilot_(actions|state)|` +
	`repo_cache|review_items|rollups|runbook_runs|sessions|smart_.*|sqlite_.*|task_versions|update_(assessments|fixes|items|reviews|runs))$`)

// noise are the columns of a setting that Farranest fills in by itself.
var noise = map[string]*regexp.Regexp{
	"api_keys":  regexp.MustCompile(`^last_used_at$`),
	"devices":   regexp.MustCompile(`^(ip|last_.*|rtt_ms|via.*|alerted_at|away_.*|back_pending)$`),
	"incidents": regexp.MustCompile(`^(status|ended_at|cause|message|notified.*|suppressed_by|end_reason)$`),
	"machines":  regexp.MustCompile(`^((status|last_seen|status_since|bye_at|latest|containers|units|addrs|gateway|os_version|agent_version)\b.*)$`),
	"monitors":  regexp.MustCompile(`^state\b.*$`),
	"tasks":     regexp.MustCompile(`^(applied_version|apply_error)$`),
	"users":     regexp.MustCompile(`^totp_last_step$`),
}

// kept: this row is a decision of somebody, not something Farranest found,
// opened or closed by itself.
func kept(table string, r map[string]any) bool {
	switch table {
	case "discovered":
		return r["state"] != "pending"
	case "kv":
		// Farranest notes the month of its last report 10 minutes after it starts,
		// and since when it reviews the house after 5.
		return r["key"] != "report.monthly" && r["key"] != "house-review"
	case "incidents":
		return r["acked_at"] != nil || r["silenced_until"] != nil
	case "maintenance":
		return fmt.Sprint(r["quiet"]) == "0"
	}
	return true
}

func (s State) farranest(tables map[string][]map[string]any) error {
	if len(tables["monitors"]) == 0 {
		return errors.New("Farranest's settings have no monitors")
	}
	for table, rows := range tables {
		if records.MatchString(table) {
			continue
		}
		used := map[string]bool{}
		for _, r := range rows {
			if !kept(table, r) {
				continue
			}
			for c, v := range r {
				var j any
				if t, ok := v.(string); ok && t != "" && strings.ContainsAny(t[:1], "{[") && decode(t, &j) == nil {
					r[c] = j
				}
			}
			config, _ := r["config"].(map[string]any)
			label := ""
			for _, v := range []any{config["name"], r["name"], r["key"], r["username"], r["agent"], r["ref"], r["source_ref"], r["container_id"], r["mac"], r["id"], r["child"], r["machine_id"], r["user_id"]} {
				if v != nil {
					label = fmt.Sprint(v)
					break
				}
			}
			label = strings.ReplaceAll(label, "/", "_")
			for n, name := 2, label; used[label]; n++ {
				label = fmt.Sprintf("%s#%d", name, n)
			}
			used[label] = true
			s.flatten(table+"/"+label+"/", r, noise[table])
		}
	}
	return nil
}

var secret = regexp.MustCompile(`(?i)(key|secret|hash|password|token)$`)

// flatten adds every value inside v, but those whose path is noise.
func (s State) flatten(name string, v map[string]any, noise *regexp.Regexp) {
	var add func(path string, v any)
	add = func(path string, v any) {
		if noise != nil && noise.MatchString(path) {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				add(path+"."+k, e)
			}
			return
		case []any:
			if slices.ContainsFunc(x, func(e any) bool { _, ok := e.(map[string]any); return ok }) {
				for i, e := range x {
					add(fmt.Sprint(path, ".", i), e)
				}
				return
			}
			b, _ := json.Marshal(x)
			v = string(b)
		case time.Time:
			v = x.UTC().Format(time.RFC3339)
		}
		text := fmt.Sprint(v)
		if secret.MatchString(path) && text != "" {
			text = fmt.Sprintf("(hidden %.4x)", sha256.Sum256([]byte(text)))
		}
		s[name+path] = text
	}
	for k, e := range v {
		add(k, e)
	}
}

// thing is the container, file, monitor… a name belongs to.
func thing(name string) string {
	first, rest, _ := strings.Cut(name, "/")
	second, _, _ := strings.Cut(rest, "/")
	return first + "/" + second
}

const gone = "gone"

// Changed is what changed between the two, was not there or is gone, but what
// allowed takes: it gets the name and its value now ("gone" without one).
func Changed(before, after State, allowed func(name, value string) bool) []string {
	things := func(s State) map[string]bool {
		out := map[string]bool{}
		for k := range s {
			out[thing(k)] = true
		}
		return out
	}
	was, is := things(before), things(after)
	seen := map[string]bool{}
	var out []string
	say := func(k, what string) {
		if !seen[k] {
			seen[k] = true
			out = append(out, k+": "+what)
		}
	}
	clip := func(v string) string {
		if len(v) > 80 {
			v = v[:80] + "…"
		}
		return v
	}
	for k, old := range before {
		now, ok := after[k]
		if !ok {
			now = gone
		}
		switch {
		case ok && now == old, allowed(k, now):
		case !is[thing(k)]:
			say(thing(k), gone)
		default:
			say(k, clip(old)+" → "+clip(now))
		}
	}
	for k, now := range after {
		if _, ok := before[k]; ok || allowed(k, now) {
			continue
		}
		if was[thing(k)] {
			say(k, "new, "+clip(now))
		} else {
			say(thing(k), "new")
		}
	}
	slices.Sort(out)
	return out
}
