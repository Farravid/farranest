package configfile

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/l10n"
)

func lookupIn(m map[string]string) Lookup {
	return func(kind, name string) (string, error) {
		if v, ok := m[kind+":"+name]; ok {
			return v, nil
		}
		return "", errors.New("missing")
	}
}

// with puts body under monitors.a of a file that is otherwise valid.
func with(body string) string {
	return "version: 1\nmonitors:\n  a:\n    " + strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n    ") + "\n"
}

func TestParseProblems(t *testing.T) {
	const web = "name: A\ntype: http\ntarget: https://a.example.com\n"
	for _, c := range []struct {
		name, src string
		line      int
		want      string
	}{
		{"empty", "", 0, "empty"},
		{"only comments", "# nothing\n", 0, "empty"},
		{"syntax", "version: 1\nmonitors:\n  a: b: c\n", 3, "YAML is not valid"},
		{"two documents", "version: 1\n---\nversion: 1\n", 0, "more than one"},
		{"no version", "monitors: {}\n", 1, "version: 1"},
		{"other version", "version: 2\n", 1, "reads version 1"},
		{"unknown section", "version: 1\nusers: {}\n", 2, "“users” is not"},
		{"null monitors", "version: 1\nmonitors:\n", 2, "monitors: {}"},
		{"list of monitors", "version: 1\nmonitors:\n  - name: A\n", 3, "key: value"},
		{"bad key", "version: 1\nmonitors:\n  a b: {}\n", 3, "A key has"},
		{"unknown field", with(web + "intervall: 60"), 7, "“intervall” is not"},
		{"twice", with(web + "name: B"), 7, "twice"},
		{"no type", with("name: A"), 3, "needs a type"},
		{"own type", with("name: A\ntype: machine"), 5, "one of"},
		{"no name", with("type: http\ntarget: https://a.example.com"), 3, "Enter a name"},
		{"bad address", with("name: A\ntype: http\ntarget: a.example.com"), 6, "http://"},
		{"zero", with(web + "retries: 0"), 7, "above 0"},
		{"too fast", with(web + "interval: 5"), 7, "between 10 s"},
		{"text for a number", with(web + "interval: soon"), 7, "whole number"},
		{"text for a boolean", with(web + "paused: later"), 7, "true or false"},
		{"field of another type", with(web + "dnsServer: 192.0.2.1"), 7, "only for monitors of type: dns"},
		{"credentials in the address", with("name: A\ntype: http\ntarget: https://u:hunter2@a.example.com"), 6, "use “auth”"},
		{"password in the file", with(web + "auth: {type: basic, user: u, password: hunter2}"), 7, "Do not write “password”"},
		{"secret header in the file", with(web + "headers:\n  Authorization: Bearer hunter2"), 8, "Do not write “Authorization”"},
		{"unset variable", with(web + "auth: {type: bearer, token: {env: NOPE}}"), 7, "“NOPE” is not set"},
		{"unreadable secret", with(web + "auth: {type: bearer, token: {file: /nope}}"), 7, "“/nope” can't be read"},
		{"Farranest's key", with(web + "auth: {type: bearer, token: {env: FARRANEST_SECRET_KEY}}"), 7, "Farranest's own"},
		{"relative secret", with(web + "auth: {type: bearer, token: {file: nope}}"), 7, "absolute path"},
		{"body of a GET", with(web + "body: x"), 7, "set “method”"},
		{"unknown dependency", with(web + "dependsOn: b"), 7, "“b”, which is not"},
		{"itself", with(web + "dependsOn: [a]"), 7, "loop"},
		{"quiet hours", "version: 1\nnotifications:\n  quietHours: {from: \"22:00\"}\n", 3, "HH:MM"},
		{"channel address", "version: 1\nnotifications:\n  channels:\n    a:\n      url: telegram://hunter2@telegram\n", 5, "Do not write “url”"},
		{"not a channel", "version: 1\nnotifications:\n  channels:\n    a:\n      url: {env: BAD}\n", 5, "not a Shoutrrr address"},
		{"template", "version: 1\nnotifications:\n  ntfy: {topic: t, titleTemplate: \"{{.Nope\"}\n", 3, "template in"},
		{"ntfy without topic", "version: 1\nnotifications:\n  ntfy: {}\n", 3, "a topic"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, ps := Parse([]byte(c.src), lookupIn(map[string]string{"env:BAD": "nosuch://hunter2"}))
			if f != nil || len(ps) == 0 {
				t.Fatalf("accepted: %+v", f)
			}
			if ps[0].Line != c.line || !strings.Contains(ps[0].Message, c.want) {
				t.Errorf("got %q, want line %d with %q", ps[0], c.line, c.want)
			}
			if s := fmt.Sprint(ps); strings.Contains(s, "hunter2") {
				t.Errorf("a secret is in the problems: %s", s)
			}
			for _, p := range ps {
				if l10n.Translate("es", p.Message) == p.Message {
					t.Errorf("not in the Spanish catalog: %s", p.Message)
				}
			}
		})
	}
}

func TestParseReportsEveryProblem(t *testing.T) {
	_, ps := Parse([]byte("version: 1\nmonitors:\n  a: {type: http, target: x}\n  b: {name: B, type: tcp}\nother: 1\n"), nil)
	if len(ps) != 3 || ps[0].Entry != "monitors.a" || ps[1].Entry != "monitors.b" || ps[2].Entry != "" {
		t.Fatalf("%v", ps)
	}
}

func TestParseMergesAndDefaults(t *testing.T) {
	f, ps := Parse([]byte(`version: 1
x-web: &web
  type: http
  interval: 120
  tags: [web]
monitors:
  a: {<<: *web, name: A, target: https://a.example.com, dependsOn: [b, "machine:atlas"]}
  b: {<<: *web, name: B, target: https://b.example.com, interval: 30}
`), nil)
	if len(ps) > 0 {
		t.Fatal(ps)
	}
	a, b := f.Monitors[0], f.Monitors[1]
	if a.Item.Config.Interval != 120 || b.Item.Config.Interval != 30 || a.Item.Config.Tags[0] != "web" || !a.Item.Config.Notify {
		t.Errorf("%+v %+v", a, b)
	}
	if fmt.Sprint(a.Item.DependsOn, a.Machines) != "[b] [atlas]" {
		t.Errorf("%v %v", a.Item.DependsOn, a.Machines)
	}
}

// Merges that refer to themselves or multiply end instead of using all the memory.
func TestParseAliasBomb(t *testing.T) {
	src := "version: 1\nx-0: &a0 {k: 1}\n"
	for i := 1; i <= 9; i++ {
		src += fmt.Sprintf("x-%d: &a%d {<<: [%s]}\n", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*a%d,", i-1), 20), ","))
	}
	for _, s := range []string{src + "monitors: *a9\n", "version: 1\nmonitors: &m {<<: *m}\n"} {
		if f, ps := Parse([]byte(s), nil); f != nil || len(ps) == 0 {
			t.Error("accepted")
		}
	}
}
