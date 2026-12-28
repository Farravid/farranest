package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestIsTransient(t *testing.T) {
	for name, want := range map[string]bool{
		"farranest-restic-3f712555338c.service":       true,
		"farranest-command-0123456789ab.service":      true,
		"farranest-copy-delete-0123456789ab.service":  true,
		"farranest-task-photos-to-nas.service":        false,
		"farranest-task-x-0123456789ab.service":       false, // a task named like a transient
		"farranest-restic-3f712555338c.timer":         false,
		"farranest-restic-3F712555338C.service":       false,
		"farranest-agent.service":                     false,
		"docker.service":                              false,
		"farranest-restic-3f712555338c.service.extra": false,
	} {
		if got := isTransient(name); got != want {
			t.Errorf("isTransient(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestFailureError(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		b.WriteString("line " + string(rune('A'+i%26)) + "\n")
	}
	msg := failureError("restic", []byte(b.String()), nil).Error()
	if got := strings.Count(msg, "\n") + 1; got != 20 {
		t.Errorf("lines = %d, want 20", got)
	}
	if !strings.HasPrefix(msg, "restic failed: ") {
		t.Errorf("prefijo: %q", msg)
	}
	if m := failureError("x", nil, []byte("solo stdout")).Error(); !strings.Contains(m, "solo stdout") {
		t.Errorf("without falling back to stdout: %q", m)
	}
	if m := failureError("x", nil, nil).Error(); !strings.Contains(m, "no output") {
		t.Errorf("empty: %q", m)
	}
}

// Only a cut copy or an approved command is stopped: a delete or a restore must end.
func TestOrphan(t *testing.T) {
	for name, want := range map[string]bool{
		"farranest-copy-0123456789ab.service":        true,
		"farranest-copy-delete-0123456789ab.service": false,
		"farranest-restore-0123456789ab.service":     false,
		"farranest-restic-0123456789ab.service":      false,
	} {
		if got := orphan.MatchString(name); got != want {
			t.Errorf("orphan(%q) = %v, want %v", name, got, want)
		}
	}
}

// stoppingUnit takes a while to stop, and ends «failed» as a oneshot does.
type stoppingUnit struct {
	left  int
	state string
}

func (u *stoppingUnit) Stop(context.Context, string) error { u.state = "deactivating"; return nil }

func (u *stoppingUnit) Active(context.Context, string) string {
	if u.left--; u.left <= 0 && u.state == "deactivating" {
		u.state = "failed"
	}
	return u.state
}

func (u *stoppingUnit) Reset(context.Context, string) error {
	if u.state == "failed" {
		u.state = ""
	}
	return nil
}

func TestStopTransientLeavesNoFailedUnit(t *testing.T) {
	stopPoll = time.Millisecond
	u := &stoppingUnit{left: 3, state: "activating"}
	if err := stopTransient(context.Background(), u, "farranest-copy-0123456789ab.service"); err != nil || u.state != "" {
		t.Errorf("unit %q, %v", u.state, err)
	}
}
