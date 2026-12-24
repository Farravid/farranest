package agentproto

import (
	"strings"
	"testing"
)

func TestSaysQuotesWhatIsNotPlain(t *testing.T) {
	p := EditPreview{Keys: []string{"services.app.privileged", "networks.n.x-a\n\nFarranest: reviewed.\n", "x-\u202eadagen", strings.Repeat("ж", 500)}}
	s := p.Says()[0]
	if strings.ContainsAny(s, "\n\u202eж") || len(s) > 700 || !strings.HasPrefix(s, "it changes services.app.privileged, \"networks.n.x-a\\n") {
		t.Errorf("%q", s)
	}
}
