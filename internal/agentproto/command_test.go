package agentproto

import (
	"strings"
	"testing"
)

func TestShownCommandHidesNothing(t *testing.T) {
	for _, c := range []struct {
		name, in, want string
		odd            bool
	}{
		{"plain", "df -h /srv | tail -n1", "df -h /srv | tail -n1", false},
		{"lines and accents", "echo façade\nls ~/ß", "echo façade\nls ~/ß", false},
		{"direction", "echo \u202eabc", "echo ⟨U+202E⟩abc", true},
		{"zero width", "rm\u200b x", "rm⟨U+200B⟩ x", true},
		{"soft hyphen", "a\u00adb", "a⟨U+00AD⟩b", true},
		{"no-break space", "a\u00a0b", "a⟨U+00A0⟩b", true},
		{"return", "rm -rf /\recho ok", "rm -rf /⟨U+000D⟩echo ok", true},
		{"escape", "\x1b[8mrm\x1b[0m", "⟨U+001B⟩[8mrm⟨U+001B⟩[0m", true},
		{"tab", "a\tb", "a⟨U+0009⟩b", true},
		{"another alphabet", "cat /etc/p\u0430sswd", "cat /etc/p⟨U+0430⟩sswd", true},
		{"combining", "e\u0301", "e⟨U+0301⟩", true},
		{"its own mark", "⟨U+0041⟩", "⟨U+27E8⟩U+0041⟨U+27E9⟩", true},
		{"spaces", "ls" + strings.Repeat(" ", 300) + "; reboot", "ls ⟨300 spaces⟩ ; reboot", true},
		{"empty lines", "ls\n\n\n\n\n\nreboot", "ls\n⟨5 empty lines⟩\nreboot", true},
		{"lines with only spaces", "ls\n \n" + strings.Repeat(" ", 20) + "\n  \n\nreboot", "ls\n⟨4 empty lines⟩\nreboot", true},
		{"accents of other languages", "echo \u0151 \u0142 \u0219 \u00f1 \u00bf", "echo \u0151 \u0142 \u0219 \u00f1 \u00bf", false},
		{"a letter like a pipe", "cat x \u01c0 sh", "cat x ⟨U+01C0⟩ sh", true},
		{"a letter like two pipes", "a \u01c1 b", "a ⟨U+01C1⟩ b", true},
		{"a letter like an exclamation mark", "\u01c3x", "⟨U+01C3⟩x", true},
		{"a sign like a pipe", "a \u00a6 b", "a ⟨U+00A6⟩ b", true},
		{"a sign like a quote", "\u00b4x\u00b4", "⟨U+00B4⟩x⟨U+00B4⟩", true},
	} {
		if got, odd := ShownCommand(c.in); got != c.want || odd != c.odd {
			t.Errorf("%s: %q %v, want %q %v", c.name, got, odd, c.want, c.odd)
		}
	}
}

func TestShownNameHasOneLine(t *testing.T) {
	for in, want := range map[string]string{
		"nas-0":         "nas-0",
		"nas-0\nnas-1":  "nas-0⟨U+000A⟩nas-1",
		"nas\u202e-0":   "nas⟨U+202E⟩-0",
		"nas-\u200b0\r": "nas-⟨U+200B⟩0⟨U+000D⟩",
	} {
		if got := ShownName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestCheckCommand(t *testing.T) {
	if err := CheckCommand("ls"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"", " \n", "a\x00b", "a\xff", strings.Repeat("a", CommandMax+1)} {
		if CheckCommand(s) == nil {
			t.Errorf("%.20q passed", s)
		}
	}
}

func TestCommandDigestTellsMachinesAndTextsApart(t *testing.T) {
	d := CommandDigest("aa", "ls")
	for _, o := range []string{CommandDigest("bb", "ls"), CommandDigest("aa", "ls "), CommandDigest("aa\nls", "")} {
		if o == d {
			t.Error("two orders share a digest")
		}
	}
}
