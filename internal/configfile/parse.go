// Package configfile applies the monitors and notification settings that a
// person keeps in a YAML file (FARRANEST_CONFIG_PATH), usually in git.
package configfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"
	"gopkg.in/yaml.v3"

	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/uptime"
)

const (
	maxFile     = 1 << 20
	maxMonitors = 1000
	maxItems    = 50 // in one list of a monitor
)

// File is a file that passed every check that needs no database.
type File struct {
	// HasMonitors tells "monitors: {}" from a file without the section.
	HasMonitors bool
	HasChannels bool // the same for "channels: {}"
	Monitors    []Monitor
	Quiet       *settings.QuietHours
	Ntfy        *settings.Ntfy          // Token in plain
	Channels    []settings.ShoutrrrConf // URL in plain
	secrets     []string
}

type Monitor struct {
	Item uptime.ManagedItem
	// Machine runs the container (docker); Machines are the machines it
	// depends on. Both by name.
	Machine  string
	Machines []string
	// CheckFrom is the machine whose agent makes the check.
	CheckFrom string
	line      int
	lines     map[string]int // where each field is
}

func (m Monitor) lineOf(field string) int {
	if l := m.lines[field]; l > 0 {
		return l
	}
	return m.line
}

var errTooLarge = errors.New("too large")

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errTooLarge
	}
	return b, err
}

// Read reads and checks the file at path. Without a lookup, secret references
// are checked but not read.
func Read(path string, lookup Lookup) (*File, []Problem) {
	b, problems := load(path)
	if problems != nil {
		return nil, problems
	}
	return Parse(b, lookup)
}

func load(path string) ([]byte, []Problem) {
	b, err := readLimited(path, maxFile)
	msg := ""
	switch {
	case err == nil:
		return b, nil
	case errors.Is(err, os.ErrNotExist):
		msg = "The file does not exist"
	case errors.Is(err, os.ErrPermission):
		msg = "Farranest has no permission to read the file"
	case errors.Is(err, errTooLarge):
		msg = "The file is larger than 1 MB"
	default:
		msg = "The file can't be read"
	}
	return nil, []Problem{{Message: msg}}
}

var (
	yamlLine = regexp.MustCompile(`line (\d+): `)
	keyRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// Parse checks the whole file and returns every problem it finds.
func Parse(data []byte, lookup Lookup) (*File, []Problem) {
	p := &parser{lookup: lookup}
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	err := dec.Decode(&doc)
	if errors.Is(err, io.EOF) || err == nil && (len(doc.Content) == 0 || isNull(doc.Content[0])) {
		return nil, []Problem{{Message: "The file is empty"}}
	}
	if err != nil {
		// The library's text can quote the file: only its line is kept.
		line := 0
		if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
			line, _ = strconv.Atoi(m[1])
		}
		return nil, []Problem{{Line: line, Message: "The YAML is not valid here: check the indentation, the quotes and the colons"}}
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, []Problem{{Message: "The file has more than one YAML document (---): keep one"}}
	}
	f := &File{}
	top, ok := p.fields(doc.Content[0])
	if !ok {
		return nil, p.problems
	}
	version := false
	for _, x := range top {
		switch {
		case x.name == "version":
			version = true
			if x.val.Kind != yaml.ScalarNode || x.val.Value != "1" {
				p.fail(x.key, "This Farranest reads version 1 of the file")
			}
		case x.name == "monitors":
			p.monitors(f, x)
		case x.name == "notifications":
			p.notifications(f, x)
		case strings.HasPrefix(x.name, "x-"): // a place for anchors
		default:
			p.fail(x.key, "“%s” is not a setting of this section", x.name)
		}
	}
	p.entry = ""
	if !version {
		p.failAt(1, "The file needs “version: 1”")
	}
	if len(p.problems) > 0 {
		slices.SortStableFunc(p.problems, func(a, b Problem) int { return a.Line - b.Line })
		return nil, p.problems
	}
	f.secrets = p.secrets
	return f, nil
}

func (p *parser) monitors(f *File, x field) {
	if isNull(x.val) {
		p.fail(x.key, "“monitors” is empty: write “monitors: {}” to have none")
		return
	}
	f.HasMonitors = true
	list, _ := p.fields(x.val)
	if len(list) > maxMonitors {
		p.fail(x.key, "The file has more than %d monitors", maxMonitors)
		return
	}
	keys := map[string]bool{}
	adopted := map[int64]bool{}
	for _, e := range list {
		p.entry = "monitors." + e.name
		if !keyRe.MatchString(e.name) {
			p.entry = "monitors"
			p.fail(e.key, "A key has 1 to 64 letters, digits, dots, hyphens or underscores, and starts with a letter or digit")
			continue
		}
		m, ok := p.monitor(e)
		if a := m.Item.Adopt; a != 0 {
			if adopted[a] {
				p.failAt(m.lineOf("adopt"), "Another entry already adopts that monitor")
			}
			adopted[a] = true
		}
		// Also the wrong ones, so what depends on them is not reported too.
		keys[e.name] = true
		if ok {
			f.Monitors = append(f.Monitors, m)
		}
	}
	deps := map[string][]string{}
	for _, m := range f.Monitors {
		p.entry = "monitors." + m.Item.Key
		for _, d := range m.Item.DependsOn {
			if !keys[d] {
				p.failAt(m.lineOf("dependsOn"), "It depends on “%s”, which is not in the file", d)
			}
		}
		deps[m.Item.Key] = m.Item.DependsOn
	}
	for _, m := range f.Monitors {
		if loops(m.Item.Key, deps) {
			p.entry = "monitors." + m.Item.Key
			p.failAt(m.lineOf("dependsOn"), "%s", uptime.ErrorTexts["dependency_cycle"])
		}
	}
	p.entry = ""
}

// loops reports whether following deps from key leads back to it.
func loops(key string, deps map[string][]string) bool {
	seen := map[string]bool{}
	todo := slices.Clone(deps[key])
	for len(todo) > 0 {
		k := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if k == key {
			return true
		}
		if !seen[k] {
			seen[k] = true
			todo = append(todo, deps[k]...)
		}
	}
	return false
}

// types are the monitors a person creates; the rest are Farranest's own.
var types = []string{"http", "tcp", "ping", "dns", "docker", "tls", "domain", "push"}

// only names the types a field is for; a field that is not here is for all.
var only = map[string][]string{
	"target":         {"http", "tcp", "ping", "dns", "docker", "tls", "domain"},
	"expectedStatus": {"http"}, "degradedCodes": {"http"}, "keyword": {"http"}, "keywordMode": {"http"},
	"jsonPath": {"http"}, "jsonExpected": {"http"}, "allowLoginPage": {"http"}, "method": {"http"},
	"headers": {"http"}, "body": {"http"}, "auth": {"http"}, "ignoreTls": {"http"},
	"tlsWarnDays":   {"http", "tls"},
	"dnsRecordType": {"dns"}, "dnsServer": {"dns"}, "dnsExpected": {"dns"},
	"domainWarnDays": {"domain"}, "grace": {"push"}, "machine": {"docker"},
	"checkFrom": {"http", "tcp", "ping", "dns"},
}

// errorField is where to look for each error of Config.Validate.
var errorField = map[string]string{
	"name_required": "name", "target_required": "target", "invalid_url": "target", "invalid_domain": "target",
	"invalid_interval": "interval", "invalid_timeout": "timeout", "invalid_retries": "retries",
	"invalid_grace": "grace", "invalid_retry_interval": "retryInterval", "invalid_expected_status": "expectedStatus",
	"invalid_domain_warn": "domainWarnDays", "invalid_method": "method", "invalid_header": "headers",
	"body_too_large": "body", "invalid_auth": "auth", "auth_secret_required": "auth", "dependency_cycle": "dependsOn",
	"check_machine_unknown":      "checkFrom",
	uptime.ErrAdoptOther.Error(): "adopt", uptime.ErrAdoptTaken.Error(): "adopt",
}

func reason(err error) string {
	switch {
	case errors.Is(err, uptime.ErrAdoptOther):
		return "The monitor to adopt has another type, name and target: check its number"
	case errors.Is(err, uptime.ErrAdoptTaken):
		return "Another entry already adopts that monitor"
	}
	if msg, ok := uptime.ErrorTexts[err.Error()]; ok {
		return msg
	}
	return "The entry is not valid"
}

func (p *parser) monitor(e field) (Monitor, bool) {
	before := len(p.problems)
	m := Monitor{line: e.key.Line, lines: map[string]int{}}
	m.Item.Key = e.name
	c := &m.Item.Config
	c.Notify = true
	fs, ok := p.fields(e.val)
	if !ok {
		return m, false
	}
	// The type first: it says which fields belong.
	for _, x := range fs {
		m.lines[x.name] = x.key.Line
		if x.name == "type" {
			c.Type = p.oneOf(x, types...)
		}
	}
	if m.lines["type"] == 0 {
		p.fail(e.key, "The entry needs a type: %s", strings.Join(types, ", "))
	}
	for _, x := range fs {
		if t := only[x.name]; t != nil && c.Type != "" && !slices.Contains(t, c.Type) {
			p.fail(x.key, "“%s” is only for monitors of type: %s", x.name, strings.Join(t, ", "))
			continue
		}
		switch x.name {
		case "type":
		case "name":
			c.Name = p.text(x)
		case "target":
			c.Target = p.text(x)
			if u, err := url.Parse(c.Target); err == nil && u.User != nil {
				p.fail(x.key, "Do not write a user or password in the address: use “auth”")
			}
		case "adopt":
			m.Item.Adopt = int64(p.number(x))
		case "group":
			c.Group = p.text(x)
		case "tags":
			c.Tags = p.texts(x)
		case "interval":
			c.Interval = p.number(x)
		case "timeout":
			c.Timeout = p.number(x)
		case "retries":
			c.Retries = p.number(x)
		case "retryInterval":
			c.RetryInterval = p.number(x)
		case "grace":
			c.Grace = p.number(x)
		case "expectedStatus":
			c.ExpectedStatus = p.text(x)
		case "degradedCodes":
			c.DegradedCodes = []int{}
			for _, n := range p.list(x) {
				v := p.number(field{x.name, n, deref(n)})
				if v != 0 && (v < 100 || v > 599) {
					p.fail(n, "An HTTP code goes from 100 to 599")
				}
				c.DegradedCodes = append(c.DegradedCodes, v)
			}
		case "keyword":
			c.Keyword = p.text(x)
		case "keywordMode":
			c.KeywordMode = p.oneOf(x, "present", "absent")
		case "jsonPath":
			c.JSONPath = p.text(x)
		case "jsonExpected":
			c.JSONExpected = p.text(x)
		case "dnsRecordType":
			c.DNSRecordType = p.oneOf(x, dnsTypes...)
		case "dnsServer":
			c.DNSServer = p.text(x)
		case "dnsExpected":
			c.DNSExpected = p.text(x)
		case "tlsWarnDays":
			c.TLSWarnDays = p.number(x)
		case "domainWarnDays":
			c.DomainWarnDays = p.number(x)
		case "ignoreTls":
			c.IgnoreTLS = p.flag(x)
		case "allowLoginPage":
			c.AllowLoginPage = p.flag(x)
		case "method":
			c.Method = p.text(x)
		case "headers":
			c.Headers = p.headers(x)
		case "body":
			if p.text(x) != "" {
				c.Body = x.val.Value
			}
		case "auth":
			p.auth(c, x)
		case "dependsOn":
			for _, d := range p.texts(x) {
				if name, ok := strings.CutPrefix(d, "machine:"); ok {
					m.Machines = append(m.Machines, strings.TrimSpace(name))
				} else {
					m.Item.DependsOn = append(m.Item.DependsOn, d)
				}
			}
		case "paused":
			c.Paused = p.flag(x)
		case "notify":
			c.Notify = p.flag(x)
		case "machine":
			m.Machine = p.text(x)
		case "checkFrom":
			if m.CheckFrom = p.text(x); m.CheckFrom == "" {
				p.fail(x.key, "“checkFrom” needs the name of a machine")
			}
		default:
			p.fail(x.key, "“%s” is not a setting of this section", x.name)
		}
	}
	if len(p.problems) == before {
		// The body of a GET is dropped without a word; the file should not
		// say something that is not done.
		body := c.Body
		m.Item.RetriesUnset = c.Retries == 0
		c.ApplyDefaults()
		if body != "" && c.Body == "" {
			p.failAt(m.lineOf("body"), "A GET or HEAD request sends no body: set “method”")
		} else if err := c.Validate(); err != nil {
			p.failAt(m.lineOf(errorField[err.Error()]), "%s", reason(err))
		}
	}
	return m, len(p.problems) == before
}

var dnsTypes = []string{"A", "AAAA", "CNAME", "MX", "TXT", "NS"}

// secretHeader: a header that usually carries a credential.
func secretHeader(name string) bool {
	n := strings.ToLower(name)
	if n == "authorization" || n == "proxy-authorization" || n == "cookie" {
		return true
	}
	for _, s := range []string{"token", "secret", "password", "api-key", "apikey", "auth-key", "access-key"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

func (p *parser) headers(x field) []uptime.HTTPHeader {
	fs, _ := p.fields(x.val)
	var out []uptime.HTTPHeader
	for _, h := range fs {
		switch {
		case h.val.Kind == yaml.MappingNode:
			v := p.secret(h)
			if v != "" && !httpguts.ValidHeaderFieldValue(v) {
				p.fail(h.key, "%s", uptime.ErrorTexts["invalid_header"])
			}
			out = append(out, uptime.HTTPHeader{Name: h.name, Value: v, Secret: true})
		case secretHeader(h.name):
			p.fail(h.key, "Do not write “%s” here: use {env: VARIABLE} or {file: /path}", h.name)
		default:
			out = append(out, uptime.HTTPHeader{Name: h.name, Value: p.text(h)})
		}
	}
	return out
}

func (p *parser) auth(c *uptime.Config, x field) {
	fs, ok := p.fields(x.val)
	if !ok {
		return
	}
	has := map[string]bool{}
	for _, a := range fs {
		has[a.name] = true
		switch a.name {
		case "type":
			c.Auth = p.oneOf(a, "basic", "bearer")
		case "user":
			c.AuthUser = p.text(a)
		case "password", "token":
			c.AuthSecret = p.secret(a)
		default:
			p.fail(a.key, "“%s” is not a setting of this section", a.name)
		}
	}
	switch {
	case !has["type"]:
		p.fail(x.key, "“auth” needs a type: basic or bearer")
	case c.Auth == "basic" && (has["token"] || !has["user"] || !has["password"]):
		p.fail(x.key, "“auth” of type basic needs “user” and “password”")
	case c.Auth == "bearer" && (has["user"] || has["password"] || !has["token"]):
		p.fail(x.key, "“auth” of type bearer needs only “token”")
	}
}

func (p *parser) notifications(f *File, x field) {
	p.entry = "notifications"
	fs, _ := p.fields(x.val)
	for _, n := range fs {
		p.entry = "notifications." + n.name
		switch n.name {
		case "quietHours":
			p.quiet(f, n)
		case "ntfy":
			p.ntfy(f, n)
		case "channels":
			list, ok := p.fields(n.val)
			f.HasChannels = ok
			for _, c := range list {
				p.entry = "notifications.channels." + c.name
				if !keyRe.MatchString(c.name) {
					p.entry = "notifications.channels"
					p.fail(c.key, "A key has 1 to 64 letters, digits, dots, hyphens or underscores, and starts with a letter or digit")
					continue
				}
				p.channel(f, c)
			}
		default:
			p.entry = "notifications"
			p.fail(n.key, "“%s” is not a setting of this section", n.name)
		}
	}
	p.entry = ""
}

func (p *parser) quiet(f *File, x field) {
	fs, ok := p.fields(x.val)
	if !ok {
		return
	}
	q := settings.QuietHours{Enabled: true}
	for _, a := range fs {
		switch a.name {
		case "enabled":
			q.Enabled = p.flag(a)
		case "from":
			q.From = p.text(a)
		case "to":
			q.To = p.text(a)
		default:
			p.fail(a.key, "“%s” is not a setting of this section", a.name)
		}
	}
	if !settings.ValidClock(q.From) || !settings.ValidClock(q.To) || q.From == q.To {
		p.fail(x.key, "Quiet hours need a start and an end as HH:MM, and they must differ")
	}
	f.Quiet = &q
}

// route reads the fields every channel has; it reports whether a is one.
func (p *parser) route(r *settings.Route, a field) bool {
	switch a.name {
	case "minSeverity":
		r.MinSeverity = p.oneOf(a, "info", "warning", "critical")
	case "titleTemplate", "bodyTemplate":
		v := p.text(a)
		if _, err := notify.ParseTemplate(v); err != nil {
			p.fail(a.key, "The template in “%s” is not valid", a.name)
		}
		if a.name == "titleTemplate" {
			r.TitleTemplate = v
		} else {
			r.BodyTemplate = v
		}
	default:
		return false
	}
	return true
}

func httpURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

func (p *parser) ntfy(f *File, x field) {
	before := len(p.problems)
	fs, ok := p.fields(x.val)
	if !ok {
		return
	}
	n := settings.Ntfy{Enabled: true, Server: "https://ntfy.sh"}
	for _, a := range fs {
		switch a.name {
		case "enabled":
			n.Enabled = p.flag(a)
		case "server":
			if n.Server = strings.TrimRight(p.text(a), "/"); !httpURL(n.Server) {
				p.fail(a.key, "“%s” needs an http:// or https:// address without a user or password", a.name)
			}
		case "topic":
			// Whoever knows the topic reads the notices, so it can be a
			// secret too.
			if a.val.Kind == yaml.MappingNode {
				n.Topic = p.secret(a)
			} else {
				n.Topic = p.text(a)
			}
		case "token":
			n.Token = p.secret(a)
		case "clickBaseUrl":
			if n.ClickBaseURL = p.text(a); !httpURL(n.ClickBaseURL) {
				p.fail(a.key, "“%s” needs an http:// or https:// address without a user or password", a.name)
			}
		default:
			if !p.route(&n.Route, a) {
				p.fail(a.key, "“%s” is not a setting of this section", a.name)
			}
		}
	}
	if n.Enabled && n.Topic == "" && len(p.problems) == before {
		p.fail(x.key, "ntfy needs the server address and a topic")
	}
	f.Ntfy = &n
}

func (p *parser) channel(f *File, x field) {
	before := len(p.problems)
	fs, ok := p.fields(x.val)
	if !ok {
		return
	}
	c := settings.ShoutrrrConf{ID: channelID(x.name), Name: x.name, Enabled: true}
	for _, a := range fs {
		switch a.name {
		case "name":
			c.Name = p.text(a)
		case "enabled":
			c.Enabled = p.flag(a)
		case "url":
			c.URL = p.secret(a)
			// The library's reason can quote the address, so it is left out.
			if p.lookup != nil && c.URL != "" && notify.ValidateShoutrrrURL(c.URL) != nil {
				p.fail(a.key, "The secret in “url” is not a Shoutrrr address")
			}
		default:
			if !p.route(&c.Route, a) {
				p.fail(a.key, "“%s” is not a setting of this section", a.name)
			}
		}
	}
	if len(p.problems) == before && (c.URL == "" || c.Name == "") {
		p.fail(x.key, "The channel needs “url”, and its name can't be empty")
	}
	f.Channels = append(f.Channels, c)
}

func channelID(key string) string { return "file-" + key }

// Summary counts what a file declares, for the command that checks it.
func (f *File) Summary() string {
	return fmt.Sprintf("monitors: %d, notification channels: %d", len(f.Monitors), len(f.Channels))
}
