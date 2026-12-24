package uptime

import (
	"fmt"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/dockerapi"
)

// RestartTracker remembers, per monitor, when a container's RestartCount went
// up, so a crash loop is caught even between two checks that see it running.
type RestartTracker struct {
	mu   sync.Mutex
	last map[int64]int
	ups  map[int64][]time.Time
}

const (
	loopRestarts = 3
	loopWindow   = 10 * time.Minute
)

func (t *RestartTracker) observe(id int64, count int, now time.Time) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last, t.ups = map[int64]int{}, map[int64][]time.Time{}
	}
	prev, seen := t.last[id]
	t.last[id] = count
	ups := prune(t.ups[id], now.Add(-loopWindow))
	if seen && count > prev {
		for i := 0; i < count-prev && i < loopRestarts; i++ {
			ups = append(ups, now)
		}
	}
	t.ups[id] = ups
	return len(ups)
}

// Forget drops what is known of a monitor's restarts, after Farranest changed
// or restarted its container to fix it: those from before say nothing about how
// it is now.
func (t *RestartTracker) Forget(id int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.last, id)
	delete(t.ups, id)
}

// KindContainerGone: the container no longer exists (Docker says 404, or the
// agent's list no longer has it). Someone removed it: the monitor is retired.
const KindContainerGone = "container_gone"

// ContainerGone is the observation for a container that no longer exists.
func ContainerGone(now time.Time, where string) Observation {
	return Observation{At: now, Outcome: OutcomeGone, Kind: KindContainerGone, Message: "The container no longer exists " + where}
}

func restartedMsg(n int) string {
	if n == 1 {
		return "Restarted once in 10 minutes"
	}
	return fmt.Sprintf("Restarted %d times in 10 minutes", n)
}

// ContainerObservation judges a container by its state first and its
// healthcheck second, so a stopped or crash-looping container is a failure
// even when it declares no healthcheck.
func ContainerObservation(in *dockerapi.Inspect, tr *RestartTracker, id int64, now time.Time) Observation {
	st := in.State
	o := Observation{At: now}
	restarts := 0
	if tr != nil {
		restarts = tr.observe(id, in.RestartCount, now)
	}
	switch {
	case st.Restarting:
		o.Outcome, o.Kind = OutcomeFail, "restart_loop"
		o.Message = fmt.Sprintf("Restarting in a loop (last exit code %d, %d restarts in total)", st.ExitCode, in.RestartCount)
	case !st.Running && st.OOMKilled:
		o.Outcome, o.Kind = OutcomeFail, "oom"
		o.Message = "Stopped: the system killed it for lack of memory (OOMKilled)"
	case !st.Running:
		o.Outcome, o.Kind = OutcomeFail, "container_stopped"
		status := st.Status
		if status == "" {
			status = "stopped"
		}
		o.Message = fmt.Sprintf("The container is %s (exit code %d)", status, st.ExitCode)
	case restarts >= loopRestarts:
		o.Outcome, o.Kind = OutcomeFail, "restart_loop"
		o.Message = restartedMsg(restarts)
		if st.OOMKilled {
			o.Message += " (the last one for lack of memory)"
		}
	case st.Health == nil:
		o.Outcome, o.Message = OutcomeOK, "Running (no healthcheck defined)"
	case st.Health.Status == "healthy":
		o.Outcome, o.Message = OutcomeOK, "Running and healthy"
	case st.Health.Status == "starting":
		o.Outcome, o.Message = OutcomeDegraded, "Starting: the healthcheck has not finished yet"
	default:
		o.Outcome, o.Message = OutcomeFail, "Its healthcheck fails ("+st.Health.Status+")"
	}
	return o
}
