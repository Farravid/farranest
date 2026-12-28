//go:build !linux && !windows

package agent

import (
	"os"
	"runtime"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Other systems only report the basics; farranest-agent ships for Linux and Windows.
type other struct{}

func NewSystem() System { return other{} }

func (other) Inventory() agentproto.Inventory {
	host, _ := os.Hostname()
	return agentproto.Inventory{Hostname: host, OS: runtime.GOOS, Arch: runtime.GOARCH, Chassis: "unknown", Power: "always"}
}

func (other) Sample() agentproto.Metrics {
	return agentproto.Metrics{At: time.Now().UnixMilli(), Disks: []agentproto.Disk{}, GPUs: []agentproto.GPU{}, CPU: agentproto.CPU{Cores: runtime.NumCPU()}}
}
