//go:build !linux

package scanner

import (
	"context"
	"errors"
	"net"
	"time"
)

var errLinuxOnly = errors.New("farranest-scanner solo barre redes en Linux")

func arpSweep(context.Context, *net.Interface, net.IP, []net.IP, time.Duration) (map[string]Hit, error) {
	return nil, errLinuxOnly
}

func neighbors() (map[string]string, error) { return nil, errLinuxOnly }

// ParseProcARP exists on every platform so tests and callers compile.
func ParseProcARP(string) map[string]string { return map[string]string{} }
