package configfile

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/uptime"
)

var notKey = regexp.MustCompile(`[^a-z0-9]+`)

// Export writes the monitors a person created as a file Farranest can read
// back. Secrets are not in it: each one becomes a variable to set.
func Export(views []uptime.View, machines []Machine) ([]byte, error) {
	keys := map[int64]string{}
	taken := map[string]bool{}
	var list []uptime.View
	for _, v := range views {
		if v.IsSystem() || v.ArchivedAt != nil {
			continue
		}
		list = append(list, v)
		if v.ConfigKey != "" {
			keys[v.ID], taken[v.ConfigKey] = v.ConfigKey, true
		}
	}
	slices.SortFunc(list, func(a, b uptime.View) int { return int(a.ID - b.ID) })
	for _, v := range list {
		if keys[v.ID] != "" {
			continue
		}
		base := strings.Trim(notKey.ReplaceAllString(strings.ToLower(v.Name), "-"), "-")
		if len(base) > 50 {
			base = strings.TrimRight(base[:50], "-")
		}
		if base == "" {
			base = "monitor"
		}
		key := base
		for i := 2; taken[key]; i++ {
			key = fmt.Sprintf("%s-%d", base, i)
		}
		keys[v.ID], taken[key] = key, true
	}
	names := map[string]int{}
	for _, m := range machines {
		names[m.Name]++
	}
	machine := map[int64]string{} // by id
	byMonitor := map[int64]string{}
	for _, m := range machines {
		if names[m.Name] == 1 {
			machine[m.ID], byMonitor[m.MonitorID] = m.Name, m.Name
		}
	}

	var env []string
	ref := func(key, what string) *yaml.Node {
		name := strings.ToUpper(strings.Trim(notKey.ReplaceAllString(strings.ToLower(key+"_"+what), "_"), "_"))
		if name[0] >= '0' && name[0] <= '9' || strings.HasPrefix(name, "FARRANEST_") {
			name = "MONITOR_" + name
		}
		for base, i := name, 2; slices.Contains(env, name); i++ {
			name = fmt.Sprintf("%s_%d", base, i)
		}
		env = append(env, name)
		n := object()
		n.Style = yaml.FlowStyle
		add(n, "env", str(name))
		return n
	}
	mons := object()
	for _, v := range list {
		key := keys[v.ID]
		def := uptime.Config{Type: v.Type}
		def.ApplyDefaults()
		m := object()
		text := func(k, val, d string) {
			if val != d {
				add(m, k, str(val))
			}
		}
		num := func(k string, val, d int) {
			if val != d && val > 0 {
				add(m, k, scalar(strconv.Itoa(val), "!!int"))
			}
		}
		flag := func(k string, val, d bool) {
			if val != d {
				add(m, k, scalar(strconv.FormatBool(val), "!!bool"))
			}
		}
		text("name", v.Name, "")
		text("type", v.Type, "")
		if v.Type != "push" {
			text("target", v.Target, "")
		}
		if v.ConfigKey == "" {
			num("adopt", int(v.ID), 0)
		}
		if v.Type == "docker" && v.MachineID != 0 {
			if name := machine[v.MachineID]; name != "" {
				text("machine", name, "")
			} else {
				m.HeadComment = "This container runs on another machine: add “machine: NAME”."
			}
		}
		if v.CheckFrom != 0 {
			name := machine[v.CheckFrom]
			if name == "" {
				// Left out, it would be checked from the hub without a word.
				name = fmt.Sprintf("machine-%d", v.CheckFrom)
				m.HeadComment = "The machine this is checked from is gone or shares its name with another: change “checkFrom”."
			}
			text("checkFrom", name, "")
		}
		text("group", v.Group, "")
		if len(v.Tags) > 0 {
			add(m, "tags", texts(v.Tags))
		}
		num("interval", v.Interval, def.Interval)
		num("timeout", v.Timeout, def.Timeout)
		num("retries", v.Retries, def.Retries)
		num("retryInterval", v.RetryInterval, def.RetryInterval)
		switch v.Type {
		case "http":
			text("expectedStatus", v.ExpectedStatus, def.ExpectedStatus)
			if !slices.Equal(v.DegradedCodes, def.DegradedCodes) {
				l := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
				for _, c := range v.DegradedCodes {
					l.Content = append(l.Content, scalar(strconv.Itoa(c), "!!int"))
				}
				add(m, "degradedCodes", l)
			}
			text("keyword", v.Keyword, "")
			if v.KeywordMode == "absent" {
				text("keywordMode", v.KeywordMode, "")
			}
			text("jsonPath", v.JSONPath, "")
			text("jsonExpected", v.JSONExpected, "")
			num("tlsWarnDays", v.TLSWarnDays, def.TLSWarnDays)
			flag("ignoreTls", v.IgnoreTLS, false)
			flag("allowLoginPage", v.AllowLoginPage, false)
			text("method", v.Method, "")
			if len(v.Headers) > 0 {
				hs := object()
				for _, h := range v.Headers {
					if h.Secret || secretHeader(h.Name) {
						add(hs, h.Name, ref(key, h.Name))
					} else {
						add(hs, h.Name, str(h.Value))
					}
				}
				add(m, "headers", hs)
			}
			text("body", v.Body, "")
			if v.Auth != "" {
				a := object()
				add(a, "type", str(v.Auth))
				if v.Auth == "basic" {
					add(a, "user", str(v.AuthUser))
					add(a, "password", ref(key, "password"))
				} else {
					add(a, "token", ref(key, "token"))
				}
				add(m, "auth", a)
			}
		case "dns":
			text("dnsRecordType", strings.ToUpper(v.DNSRecordType), def.DNSRecordType)
			text("dnsServer", v.DNSServer, "")
			text("dnsExpected", v.DNSExpected, "")
		case "tls":
			num("tlsWarnDays", v.TLSWarnDays, def.TLSWarnDays)
		case "domain":
			num("domainWarnDays", v.DomainWarnDays, def.DomainWarnDays)
		case "push":
			num("grace", v.Grace, def.Grace)
		}
		var deps []string
		lost := 0
		for _, id := range v.ParentIDs {
			switch {
			case keys[id] != "":
				deps = append(deps, keys[id])
			case byMonitor[id] != "":
				deps = append(deps, "machine:"+byMonitor[id])
			default:
				lost++
			}
		}
		if len(deps) > 0 {
			add(m, "dependsOn", texts(deps))
		}
		if lost > 0 {
			m.FootComment = fmt.Sprintf("Left out: %d dependencies on monitors that Farranest creates itself.", lost)
		}
		flag("paused", v.Paused, false)
		flag("notify", v.Notify, true)
		add(mons, key, m)
	}

	root := object()
	add(root, "version", scalar("1", "!!int"))
	add(root, "monitors", mons)
	var buf bytes.Buffer
	buf.WriteString("# Monitors exported by Farranest. Each “adopt” number links an entry to the\n# monitor that already exists, so it keeps its history.\n")
	if len(env) > 0 {
		buf.WriteString("#\n# Passwords, tokens and secret headers are not here. Set these variables in the\n# container before using the file:\n")
		for _, n := range env {
			buf.WriteString("#   " + n + "\n")
		}
	}
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	return buf.Bytes(), enc.Close()
}

func object() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func add(m *yaml.Node, key string, v *yaml.Node) {
	k := str(key)
	// The encoder writes comments on the key, not on a mapping value.
	k.HeadComment, v.HeadComment = v.HeadComment, ""
	k.FootComment, v.FootComment = v.FootComment, ""
	m.Content = append(m.Content, k, v)
}

func scalar(v, tag string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: v} }

// str quotes what YAML would read as something else ("true", "0123").
func str(v string) *yaml.Node {
	n := &yaml.Node{}
	n.SetString(v)
	return n
}

func texts(l []string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
	for _, s := range l {
		n.Content = append(n.Content, str(s))
	}
	return n
}
