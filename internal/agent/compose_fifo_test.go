//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A FIFO put where the compose was, after it was looked at, is an error: opened
// without O_NONBLOCK it would hang the agent until someone writes in it.
func TestComposeFIFODoesNotHang(t *testing.T) {
	c, app, _ := composeFixture(t)
	real, err := c.resolve(filepath.Join(app, "docker-compose.yml"), false)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(real)
	if err := syscall.Mkfifo(real, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.readReal(real); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("read a FIFO: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hung opening a FIFO")
	}
}
