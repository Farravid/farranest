package agent

import "os"

// DefaultGateway is the IPv4 default route's gateway.
func DefaultGateway() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	return parseRoute(f)
}
