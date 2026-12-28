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
	} {
		if got, odd := ShownCommand(c.in); got != c.want || odd != c.odd {
			t.Errorf("%s: %q %v, want %q %v", c.name, got, odd, c.want, c.odd)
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
