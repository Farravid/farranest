package farranest

import "embed"

// The agent install script, served by the hub at /api/v1/agent/install.sh so
// the enrollment command works without anything else.
//
//go:embed deploy/agent/install.sh
var agentScripts embed.FS

// AgentScript returns one of the embedded install scripts by file name.
func AgentScript(name string) ([]byte, error) {
	return agentScripts.ReadFile("deploy/agent/" + name)
}
