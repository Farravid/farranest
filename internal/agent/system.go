package agent

import "github.com/farravid/farranest/internal/agentproto"

// System measures the machine the agent runs on.
type System interface {
	Inventory() agentproto.Inventory
	// Sample returns current values; rates (CPU %, disk and network) are
	// computed against the previous call.
	Sample() agentproto.Metrics
}

// PowerFor is the default the machine template uses: a desktop or laptop is
// expected to be off sometimes; servers, mini PCs and VMs are not.
func PowerFor(chassis string) string {
	if chassis == "desktop" || chassis == "laptop" {
		return "intermittent"
	}
	return "always"
}

func f64(v float64) *float64 { return &v }
