package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGroupCommandEndsAllItStarted(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var out capped
	exit, err := groupCommand(ctx, "", fmt.Sprintf("echo in; (sleep 2; touch %s) & sleep 60", mark), &out)
	if s, _ := out.result(); err != nil || exit != -1 || s != "in\n" {
		t.Errorf("%d %v %q", exit, err, s)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Error("what it left in the background went on")
	}
}

func TestGroupCommandExit(t *testing.T) {
	var out capped
	exit, err := groupCommand(context.Background(), "", `echo "$HOME"; echo err >&2; exit 7`, &out)
	if s, _ := out.result(); err != nil || exit != 7 || s != "/root\nerr\n" {
		t.Errorf("%d %v %q", exit, err, s)
	}
}

// The real path. .github/e2e/commands.sh runs it as the agent's user, through
// polkit, with FARRANEST_TEST_SYSTEMD.
func TestUnitCommand(t *testing.T) {
	if os.Getenv("FARRANEST_TEST_SYSTEMD") == "" {
		t.Skip("needs systemd and to be allowed to start units: set FARRANEST_TEST_SYSTEMD")
	}
	id := func(n int) string { return fmt.Sprintf("%012x%020x", time.Now().UnixNano()&0xffffffffff+int64(n), 0) }
	var out capped
	exit, err := unitCommand(context.Background(), id(1), `x=50%; echo "$x %n $$HOME" | tr -d 0-9; echo err >&2; exit 7`, &out)
	if s, _ := out.result(); err != nil || exit != 7 || !strings.HasSuffix(s, "HOME\nerr\n") || !strings.HasPrefix(s, "% %n ") {
		t.Errorf("%d %v %q", exit, err, s)
	}
	if exit, err := unitCommand(context.Background(), id(2), "true", &out); exit != 0 || err != nil {
		t.Errorf("true: %d %v", exit, err)
	}
	mark := filepath.Join(t.TempDir(), "mark")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if exit, err := unitCommand(ctx, id(3), fmt.Sprintf("(setsid sh -c 'sleep 4; touch %s') & sleep 60", mark), &out); exit != -1 || err != nil {
		t.Errorf("cut: %d %v", exit, err)
	}
	time.Sleep(5 * time.Second)
	if _, err := os.Stat(mark); err == nil {
		t.Error("what it left in the background went on")
	}
}
