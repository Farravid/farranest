package maskedit

import (
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/redact"
)

const h = redact.Masked

const composeText = `x-env: &env
  DB_PASSWORD: hunter2hunter2
x-limits: &limits
  mem_limit: 24m
services:
  web:
    image: example/web:1
    mem_limit: 24m
    ports:
      - "8080:80"
    environment:
      TITLE: Wiki
      API_TOKEN: abcdef123456
      SMTP_PASS: qwerty987654
  db:
    image: example/db:1
    environment:
      <<: *env
`

func TestApply(t *testing.T) {
	const env = "# the wiki\nTITLE=Wiki\nDB_PASSWORD=hunter2hunter2\n"
	const jsonText = "{\n  \"port\": 80,\n  \"password\": \"hunter2hunter2\"\n}\n"
	const ini = "[db]\npassword = hunter2hunter2\nport = 1\n[mail]\nhost = mail\n"
	const pairs = "env:\n  - name: DB_PASSWORD\n    value: hunter2hunter2\n  - name: TITLE\n    value: x\n"
	for _, c := range []struct {
		name, kind, path, raw, old, new, err string
	}{
		{"a value", "compose", "c.yaml", composeText, "image: example/web:1\n    mem_limit: 24m", "image: example/web:1\n    mem_limit: 96m", ""},
		{"part of a line", "compose", "c.yaml", composeText, "8080:80", "8081:80", ""},
		{"a hidden line kept inside", "compose", "c.yaml", composeText, "TITLE: Wiki\n      API_TOKEN: " + h, "TITLE: Notes\n      API_TOKEN: " + h, ""},
		{"a line under a hidden one", "compose", "c.yaml", composeText, "SMTP_PASS: " + h + "\n", "SMTP_PASS: " + h + "\n      MORE: x\n", ""},
		{"nothing to find", "compose", "c.yaml", composeText, "nope", "x", "not in the file"},
		{"twice", "compose", "c.yaml", composeText, "mem_limit: 24m", "mem_limit: 96m", "more than once"},
		{"the secret, guessed", "compose", "c.yaml", composeText, "abcdef123456", "x", "not in the file"},
		{"a hidden value changed", "compose", "c.yaml", composeText, "API_TOKEN: " + h, "API_TOKEN: other", "hidden"},
		{"a hidden value removed", "compose", "c.yaml", composeText, "      API_TOKEN: " + h + "\n", "", "hidden"},
		{"a hidden value under another name", "compose", "c.yaml", composeText, "API_TOKEN: " + h, "TITLE2: " + h, "hidden"},
		{"another secret name", "compose", "c.yaml", composeText, "API_TOKEN: " + h, "API_SECRET: " + h, "hidden"},
		{"two hidden values swapped", "compose", "c.yaml", composeText, "API_TOKEN: " + h + "\n      SMTP_PASS: " + h, "SMTP_PASS: " + h + "\n      API_TOKEN: " + h, "hidden"},
		{"a hidden value copied", "compose", "c.yaml", composeText, "TITLE: Wiki", "TITLE: " + h, "hidden"},
		{"its parent renamed", "compose", "c.yaml", composeText, "  db:\n    image: example/db:1\n    environment:", "  db:\n    image: example/db:1\n    labels:", ""}, // only an alias: the card shows it
		{"the parent of a hidden value renamed", "compose", "c.yaml", composeText, "x-env: &env", "x-other: &env", "hidden"},
		{"its service renamed", "compose", "c.yaml", composeText, "  web:\n", "  www:\n", "hidden"},
		{"an alias to a secret", "compose", "c.yaml", composeText, "TITLE: Wiki", "TITLE: Wiki\n      <<: *env", "hidden"},
		{"an anchor moved to a secret", "compose", "c.yaml", strings.Replace(composeText, "ports:", "labels: *limits\n    ports:", 1), "x-env: &env\n  DB_PASSWORD: " + h + "\nx-limits: &limits", "x-env: &limits\n  DB_PASSWORD: " + h + "\nx-limits: &env", "hidden"},
		{"an alias to what is not one", "compose", "c.yaml", composeText, "image: example/web:1", "image: example/web:1\n    <<: *limits", ""},
		{"a secret by reference", "compose", "c.yaml", composeText, "TITLE: Wiki", "TITLE: ${DB_PASSWORD}", "copy the secret"},
		{"a secret written", "compose", "c.yaml", composeText, "TITLE: Wiki", "TITLE: Wiki\n      OTHER_TOKEN: zzzz1111zzzz", "does not write secrets"},
		{"broken YAML", "compose", "c.yaml", composeText, "TITLE: Wiki", "TITLE: [Wiki", "valid YAML"},
		{"a new variable", "env", ".env", env, "TITLE=" + h + "\n", "TITLE=" + h + "\nPORT=8080\n", ""},
		{"a variable set again", "env", ".env", env, "TITLE=" + h + "\n", "TITLE=" + h + "\nDB_PASSWORD=x\n", "already sets DB_PASSWORD"},
		{"a variable from another", "env", ".env", env, "TITLE=" + h + "\n", "TITLE=" + h + "\nCOPY=$TITLE\n", "another one"},
		{"no variable", "env", ".env", env, "# the wiki", "# the wiki\nhello there", "NAME=value"},
		{"a value of a .env", "env", ".env", env, "TITLE=" + h, "TITLE=x", "hidden"},
		{"JSON", "config", "a.json", jsonText, `"port": 80`, `"port": 81`, ""},
		{"broken JSON", "config", "a.json", jsonText, `"port": 80,`, `"port": 81`, "valid JSON"},
		{"another section", "config", "a.ini", ini, "[db]", "[public]", "hidden"},
		{"the name of a pair", "config", "a.yaml", pairs, "name: DB_PASSWORD", "name: MAIL_PASSWORD", "hidden"},
		{"the name of a pair, shown", "config", "a.yaml", pairs, "name: DB_PASSWORD", "name: BANNER", "hidden"},
		{"the file has the mark", "config", "a.ini", "a = " + h + "\nb = 1\n", "b = 1", "b = 2", "told apart"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, err := Apply(c.kind, c.path, c.raw, c.old, c.new)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("want %q, got %v\n%s", c.err, err, e.After)
				}
				if strings.Contains(err.Error(), "hunter2") {
					t.Fatalf("the error tells the secret: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(e.Raw, h) || strings.Contains(e.After+e.Before, "hunter2") {
				t.Errorf("raw:\n%s\nafter:\n%s", e.Raw, e.After)
			}
			for _, s := range []string{"hunter2hunter2", "abcdef123456", "qwerty987654"} {
				if strings.Count(e.Raw, s) != strings.Count(c.raw, s) {
					t.Errorf("%s was lost or copied:\n%s", s, e.Raw)
				}
			}
		})
	}
}

func TestDiff(t *testing.T) {
	var got []string
	for _, l := range Diff("a\nb\nc\nd\ne\nf\n", "a\nb\nc\nd\nX\nY\nf\n") {
		got = append(got, l.Op+l.Text)
	}
	if want := []string{" b", " c", " d", "-e", "+X", "+Y", " f"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// YAML ends a line where a card does not, and some characters are not seen.
func TestWhatIsNotSeen(t *testing.T) {
	const raw = "services:\n  app:\n    mem_limit: 24m\n"
	for _, c := range []string{"\u0085", "\u2028", "\u2029", "\r", "\u202e", "\u200b", "\ufeff", "\x1b", "\u00a0", "\u3000", "\u2800", "\u115f", "\u3164", "\ufe0f", "\U000e0101"} {
		if _, err := Apply("compose", "/srv/compose.yaml", raw, "    mem_limit: 24m", "    mem_limit: 24m # more memory"+c+"    privileged: true"); err == nil || !strings.Contains(err.Error(), "not seen as it is") {
			t.Errorf("%q: %v", c, err)
		}
	}
	if _, err := Apply("compose", "/srv/compose.yaml", strings.ReplaceAll(raw, "\n", "\r\n"), "    mem_limit: 24m\r\n", "    mem_limit: 48m\r\n    cpus: 1\r\n"); err != nil {
		t.Errorf("normal line ends of Windows: %v", err)
	}
}

// A reference counts as YAML reads it, however it is written.
func TestReferencesInYAML(t *testing.T) {
	const raw = "services:\n  app:\n    build:\n      context: .\n    environment:\n      TITLE: Wiki\n      LINK: ${DB_PASSWORD}\n    labels:\n      a: b\n"
	const title, label = "      TITLE: Wiki\n", "      a: b\n"
	for _, c := range []struct{ name, old, new string }{
		{"plain", title, "      TITLE: ${DB_PASSWORD}\n"},
		{"a \\x24", title, `      TITLE: "\x24{DB_PASSWORD}"` + "\n"},
		{"a \\u0024", title, `      TITLE: "\u0024{DB_PASSWORD}"` + "\n"},
		{"a letter of the name", title, `      TITLE: "${DB_\x50ASSWORD}"` + "\n"},
		{"a bracket", title, `      TITLE: "$\x7bDB_PASSWORD}"` + "\n"},
		{"a cut line", title, "      TITLE: \"$\\\n        {DB_PASSWORD}\"\n"},
		{"in a label", label, `      a: "\x24{DB_PASSWORD}"` + "\n"},
		{"a name alone", title, title + "      DB_PASSWORD:\n"},
		{"an argument of the build", "      context: .\n", "      context: .\n      args: [DB_PASSWORD]\n"},
		{"a config", "services:\n", "configs:\n  c:\n    environment: DB_PASSWORD\nservices:\n"},
		{"moved to another key", "      LINK: ${DB_PASSWORD}\n    labels:\n      a: b\n", "      OTHER: x\n    labels:\n      a: ${DB_PASSWORD}\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Apply("compose", "/srv/compose.yaml", raw, c.old, c.new); err == nil || !strings.Contains(err.Error(), "secret") {
				t.Errorf("%v", err)
			}
		})
	}
	if _, err := Apply("compose", "/srv/compose.yaml", raw, title, `      TITLE: "\x24{TITLE}"`+"\n"); err != nil {
		t.Errorf("not of a secret: %v", err)
	}
}

func TestSameChange(t *testing.T) {
	const old, new = "x: 1", "x: 2"
	long := func(pad string) string {
		return pad + "p: 1\n" + pad + "q: 1\n" + pad + "r: 1\n" + pad + "x: 1\n" + pad + "s: 1\n" + pad + "t: 1\n" + pad + "u: 1\n"
	}
	for name, c := range map[string]struct {
		here, git string
		same      bool
	}{
		"equal":                        {"a:\n" + long("  "), "a:\n" + long("  "), true},
		"another app added":            {"a:\n" + long("  "), "b:\n  y: 1\na:\n" + long("  "), true},
		"under another name":           {"a:\n" + long("  "), "b:\n" + long("  "), false},
		"another line next to it":      {"a:\n" + long("  "), "a:\n" + strings.Replace(long("  "), "r: 1", "r: 9", 1), false},
		"no names":                     {long(""), "z: 1\n" + long(""), true},
		"section":                      {"[a]\n" + long("") + "[b]\ny: 1\n", "[a]\ny: 1\n[b]\n" + long(""), false},
		"section, others added":        {"[a]\n" + long(""), "[c]\ny: 1\n[a]\n" + long(""), true},
		"list as indented as its name": {"a:\n- k: 1\n" + long("  "), "b:\n- k: 1\n" + long("  "), false},
		"another app right after it":   {"a:\n  x: 1\n", "a:\n  x: 1\nb:\n  y: 1\n", true},
		"an item told by its end":      {"l:\n  - x: 1\n    p: 1\n    q: 1\n    r: 1\n    k: a\n", "l:\n  - x: 1\n    p: 1\n    q: 1\n    r: 1\n    k: b\n", false},
		// Which of the two it is can't be told.
		"items alike": {"l:\n  {\n" + long("    ") + "  }\n  {\n    y: 1\n  }\n", "l:\n  {\n    y: 1\n  }\n  {\n" + long("    ") + "  }\n", false},
	} {
		edit := func(s string) Edit { return Edit{Before: s, After: strings.Replace(s, old, new, 1)} }
		if got := SameChange(edit(c.here), edit(c.git)); got != c.same {
			t.Errorf("%s: %v", name, got)
		}
	}
	add := func(s, after string) Edit {
		return Edit{Before: s, After: strings.Replace(s, after, after+"  n: 1\n", 1)}
	}
	tail := "  p: 1\n  q: 1\n  r: 1\n"
	if SameChange(add("a:\n"+tail+"z:\n", tail), add("b:\n"+tail+"z:\n", tail)) {
		t.Error("a line added at the end of another app")
	}
}
