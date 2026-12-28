package farranest

import "embed"

// The agent install scripts, served by the hub under /api/v1/agent so the
// enrollment commands work without anything else.
//
//go:embed deploy/agent/install.sh deploy/agent/install.ps1
var agentScripts embed.FS

// AgentScript returns one of the embedded install scripts by file name.
func AgentScript(name string) ([]byte, error) {
	return agentScripts.ReadFile("deploy/agent/" + name)
}
