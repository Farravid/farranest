package redact

import (
	"strings"
	"testing"
)

const invented = "hunter2" + "hunter2"

func TestOutputMasksWhatControlCharactersSplit(t *testing.T) {
	for name, in := range map[string]string{
		"null before the sign":  "DB_PASSWORD\x00=" + invented,
		"null in the name":      "DB_PASS\x00WORD=" + invented,
		"control in the name":   "DB_PASS\x01WORD=" + invented,
		"return in the name":    "DB_PASS\rWORD=" + invented,
		"not text":              "DB_PASS\xffWORD=" + invented,
		"zero width":            "DB_PASS\u200bWORD=" + invented,
		"colour in the name":    "DB_PASS\x1b[0mWORD=" + invented,
		"control in the colour": "DB_PASS\x1b[\x010mWORD=" + invented,
		"null in the colour":    "DB_PASS\x1b[0\x00mWORD=" + invented,
		"environ":               "LANG=C\x00DB_PASSWORD=" + invented + "\x00HOME=/root\x00",
		"environ, only secrets": "API_TOKEN=" + invented + "\x00DB_PASSWORD=" + invented + "\x00",
		"cmdline":               "mysql\x00-uroot\x00-p" + invented + "\x00",
		"cmdline, two words":    "restic\x00--password\x00" + invented + "\x00backup",
		"wide text":             "D\x00B\x00_\x00P\x00A\x00S\x00S\x00W\x00O\x00R\x00D\x00=\x00" + strings.Join(strings.Split(invented, ""), "\x00"),
	} {
		got := Output(in)
		if strings.Contains(got, invented) || !strings.Contains(got, Masked) || strings.ContainsAny(got, "\x00\x01\r\x1b") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestPlainKeepsTheRest(t *testing.T) {
	if got := Plain("a\tb\r\n\x1b[31mred\x1b[0m\nLANG=C\x00HOME=/root\x00"); got != "a\tb\nred\nLANG=C\nHOME=/root" {
		t.Errorf("%q", got)
	}
}

func TestCutOutputHasNoHalfSecrets(t *testing.T) {
	line := strings.Repeat("Qk9ndXM", 9)
	key := strings.Repeat(line+"\n", 13) + "-----END " + "PRIVATE KEY-----\n"
	for name, c := range map[string][2]string{
		"end of a key":              {Tail(key + "done\n"), Masked + "\ndone\n"},
		"end of a key, then a key":  {Tail(key + "-----BEGIN " + "PRIVATE KEY-----\n" + key + "done\n"), Masked + "\n" + Masked + "\ndone\n"},
		"end of a secret":           {Tail(invented + "\ndone\n"), "done\n"},
		"end of a secret, one line": {Tail(invented + " done"), "done"},
		"start of a secret":         {Head("ok\nghp_" + "abcdef"), "ok\n"},
		"start of a key":            {Head("ok\n-----BEGIN " + "PRIVATE KEY-----\n" + line + "\n" + line), "ok\n" + Masked},
		"one long word":             {Tail(strings.Repeat("x", 9000) + "\nlast\n"), strings.Repeat("x", 9000) + "\nlast\n"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s: %.200q, want %.200q", name, c[0], c[1])
		}
	}
}
