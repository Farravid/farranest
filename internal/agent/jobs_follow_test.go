package agent

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

// A run asked for by hand is reported when it ends, not at the next reading
// JobsInterval later.
func TestJobsFollowReportsTheEndOfARun(t *testing.T) {
	reads := 0
	j := &Jobs{Cfg: &Config{}, Root: t.TempDir(), Now: nowFixed,
		Timers: func(context.Context) ([]timerInfo, error) {
			reads++
			state := "activating"
			if reads > 2 {
				state = "inactive"
			}
			return []timerInfo{{Timer: "backup-photos.timer", Service: "backup-photos.service", ActiveState: state, Invocation: "aaa"}}, nil
		},
		Journal: func(_ context.Context, read func(io.Reader), _ ...string) error {
			start := `{"__REALTIME_TIMESTAMP":"1796093444786043","MESSAGE_ID":"` + msgStarting + `","INVOCATION_ID":"aaa","_PID":"1"}` + "\n"
			if reads > 2 {
				start += `{"__REALTIME_TIMESTAMP":"1796093449786043","MESSAGE_ID":"` + msgDeactivated + `","INVOCATION_ID":"aaa","_PID":"1"}` + "\n"
			}
			read(strings.NewReader(start))
			return nil
		},
	}
	done := make(chan struct{})
	go func() {
		j.Follow(context.Background(), "systemd:backup-photos.service", time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("still following a run that ended")
	}
	r, _ := j.Latest()
	if len(r.Jobs) != 1 || len(r.Jobs[0].Runs) != 1 || r.Jobs[0].Runs[0].Result != "ok" || reads != 3 {
		t.Fatalf("after %d reads: %+v", reads, r.Jobs)
	}
}
