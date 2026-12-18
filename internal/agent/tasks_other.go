//go:build !linux

package agent

// tasksPlatform: Farranest's tasks are systemd units, Linux only.
func tasksPlatform(*Tasks) bool { return false }
