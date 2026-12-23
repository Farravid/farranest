package search

import "testing"

func TestMatches(t *testing.T) {
	for _, c := range []struct {
		q, name string
		want    bool
	}{
		{"", "Router", true},
		{"camera", "C\u00c1mera", true},
		{"C\u00c1MERA", "camera", true},
		{"ca\u0301mera", "camera", true},
		{"homeassistant", "Home Assistant", true},
		{"home-assistant", "Home Assistant", true},
		{"home assistant", "homeassistant", true},
		{"assistant home", "Home Assistant", true},
		{"assis", "Home Assistant", true},
		{"immich_server", "immich-server", true},
		{"192.0.2.7", "http://192.0.2.7:8080/", true},
		{"192.0.2.1", "192.0.21.5", false},
		{"192.0.2.1", "192.0.2.15", true}, // still typing
		{"192-0-2-1", "192.0.2.1", true},
		{"immich2", "Immich 2", true},
		{"???", "Router", false},
		{"home - assistant", "Home Assistant", true},
		{"  ", "Router", true},
		{"nas", "Dona Sara", false},
		{"library films", "Library", false},
		{"router", "", false},
	} {
		if got := Matches(c.q, c.name); got != c.want {
			t.Errorf("%q in %q: %v", c.q, c.name, got)
		}
	}
	if !Matches("router atlas", "Router", "atlas") || Matches("routeratlas", "Router", "atlas") {
		t.Error("each word may be in another field, but no word goes across two")
	}
}
