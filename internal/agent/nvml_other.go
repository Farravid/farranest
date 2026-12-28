//go:build !linux && !windows

package agent

func loadNVML() (*nvmlAPI, error) { return nil, nil }
