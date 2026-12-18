//go:build !linux

package agent

// DefaultGateway isn't read outside Linux; the map places the machine on the
// LAN by its address instead.
func DefaultGateway() string { return "" }
