package l10n

import (
	"strings"
	"testing"
)

// Expressions compile on first use, so a bad one would only fail on the
// message that needs it: compile them all here. mayMatch must let through
// whatever its expression accepts.
func TestEveryExpressionCompilesAndPassesItsFilter(t *testing.T) {
	c := Default()
	var texts []string
	for _, e := range c.entries {
		for i := range e.sides {
			for _, arg := range []string{"7", "a: b", ""} {
				var b strings.Builder
				for _, ch := range e.sides[i].chunks {
					switch {
					case ch.arg < 0:
						b.WriteString(ch.lit)
					case ch.verb == 'd' || ch.num:
						b.WriteString("7")
					default:
						b.WriteString(arg)
					}
				}
				if !e.sides[i].mayMatch(b.String()) || !e.sides[i].re().MatchString(b.String()) {
					t.Errorf("%q does not match its own text %q", e.key, b.String())
				}
				texts = append(texts, b.String())
			}
		}
	}
	for i := 0; i < len(texts); i += len(texts)/40 + 1 {
		for _, e := range c.entries {
			for s := range e.sides {
				if e.sides[s].re().MatchString(texts[i]) && !e.sides[s].mayMatch(texts[i]) {
					t.Errorf("the filter of %q discards %q, which it matches", e.key, texts[i])
				}
			}
		}
	}
}

func BenchmarkNewCatalog(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := NewCatalog(es); err != nil {
			b.Fatal(err)
		}
	}
}
