//go:build !linux

package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
)

var errEditLinux = errors.New("changing an app's files only works on Linux")

func fileVersion(st fs.FileInfo) string {
	return fmt.Sprintf("%d-%d", st.Size(), st.ModTime().UnixNano())
}

func writable(string) error { return errEditLinux }

func dropTemp(string, string) {}

func replaceFile(string, string, []byte, string) error { return errEditLinux }

func (a *Agent) size() machineSize { return machineSize{} }

// killWhole is only for Linux, where the agent has files to change.
func killWhole(*exec.Cmd) {}
