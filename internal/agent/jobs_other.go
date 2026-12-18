//go:build !linux

package agent

// jobsPlatform: NewJobs returns nil before calling this off Linux.
func jobsPlatform(*Jobs) {}
