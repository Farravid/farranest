package uptime

import "testing"

// With two current secret headers of the same name (saved before names had to
// be unique), an undo keeps the last, the one requests send.
func TestKeepOpenableTakesLastMatchingHeader(t *testing.T) {
	e := &Engine{Reveal: fieldReveal}
	cur := &Config{Headers: []HTTPHeader{{Name: "X-Key", Value: "v1:a", Secret: true}, {Name: "x-key", Value: "v1:b", Secret: true}}}
	cfg := Config{Headers: []HTTPHeader{{Name: "X-Key", Value: "v2:unreadable", Secret: true}}}
	kept, cleared := e.keepOpenable(&cfg, cur)
	if cfg.Headers[0].Value != "v1:b" || len(kept) != 1 || len(cleared) != 0 {
		t.Fatalf("kept %q (%v, %v)", cfg.Headers[0].Value, kept, cleared)
	}
	cfg = Config{Headers: []HTTPHeader{{Name: "X-Other", Value: "v2:unreadable", Secret: true}}}
	if kept, cleared := e.keepOpenable(&cfg, cur); cfg.Headers[0].Value != "" || len(kept) != 0 || len(cleared) != 1 {
		t.Fatalf("no current header: %q (%v, %v)", cfg.Headers[0].Value, kept, cleared)
	}
}

// One header per name, whatever the case: requests send only the last.
func TestRequestRefusesRepeatedHeader(t *testing.T) {
	c := Config{Name: "api", Type: "http", Target: "https://api.example.com/", Headers: []HTTPHeader{{Name: "X-Key", Value: "a"}, {Name: "x-key", Value: "b"}}}
	c.ApplyDefaults()
	if err := c.Validate(); err == nil || err.Error() != "invalid_header" {
		t.Fatalf("repeated header: %v", err)
	}
}

// An undo doesn't hand the current secret, typed for one machine, to another.
func TestKeepOpenableStaysOnItsMachine(t *testing.T) {
	e := &Engine{Reveal: fieldReveal}
	cur := &Config{CheckFrom: 3, Auth: "bearer", AuthSecret: "v1:a", Headers: []HTTPHeader{{Name: "X-Key", Value: "v1:b", Secret: true}}}
	for from, want := range map[int64]int{3: 0, 4: 2, 0: 2} {
		cfg := Config{CheckFrom: from, Auth: "bearer", AuthSecret: "v2:unreadable", Headers: []HTTPHeader{{Name: "X-Key", Value: "v2:unreadable", Secret: true}}}
		kept, cleared := e.keepOpenable(&cfg, cur)
		if len(cleared) != want || len(kept) != 2-want || (want == 2 && cfg.AuthSecret+cfg.Headers[0].Value != "") {
			t.Errorf("from %d: kept %v, cleared %v", from, kept, cleared)
		}
	}
}
