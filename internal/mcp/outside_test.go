package mcp

import "testing"

// The prefix of an outside tool would be worth nothing if one of ours had it.
func TestNoToolLooksOutside(t *testing.T) {
	for _, d := range Tools {
		if Outside(d.Name) {
			t.Errorf("%s looks like an outside tool", d.Name)
		}
	}
}
