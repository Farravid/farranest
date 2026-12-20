package uptime

import "testing"

// With two current secret headers of the same name, an undo keeps the first,
// the one requests send, not the last.
func TestKeepOpenableTakesFirstMatchingHeader(t *testing.T) {
	e := &Engine{Reveal: fieldReveal}
	cur := &Config{Headers: []HTTPHeader{{Name: "X-Key", Value: "v1:a", Secret: true}, {Name: "x-key", Value: "v1:b", Secret: true}}}
	cfg := Config{Headers: []HTTPHeader{{Name: "X-Key", Value: "v2:unreadable", Secret: true}}}
	e.keepOpenable(&cfg, cur)
	if cfg.Headers[0].Value != "v1:a" {
		t.Fatalf("kept %q", cfg.Headers[0].Value)
	}
}
