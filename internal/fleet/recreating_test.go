package fleet

import (
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

// While `docker compose up` recreates a service it renames the old container
// to «<12 hex>_<name>» for a moment. Farranest gave that name its own monitor on
// the first update with hands.
func TestComposeRecreating(t *testing.T) {
	proj := "homeassistant"
	for _, tc := range []struct {
		name    string
		project *string
		want    bool
	}{
		{"8421e34dcfb8_homeassistant", &proj, true},
		{"homeassistant", &proj, false},
		{"8421e34dcfb8_homeassistant", nil, false}, // not compose: a name someone chose
		{"cafe_bar", &proj, false},
	} {
		if got := composeRecreating(agentproto.Container{Name: tc.name, ComposeProject: tc.project}); got != tc.want {
			t.Errorf("%s (compose %v): %v", tc.name, tc.project != nil, got)
		}
	}
}
