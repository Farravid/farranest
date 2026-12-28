//go:build !windows

package main

import (
	"errors"
	"io"
	"os"

	"github.com/farravid/farranest/internal/agent"
)

func isService() bool { return false }

func runService(*agent.Agent) error { return nil }

func logOutput() io.Writer { return os.Stderr }

func service(string) error {
	return errors.New("only on Windows; on Linux the agent is a systemd unit: use deploy/agent/install.sh")
}
