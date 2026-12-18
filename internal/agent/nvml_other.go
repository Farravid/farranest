//go:build !linux

package agent

func loadNVML() (*nvmlAPI, error) { return nil, nil }
