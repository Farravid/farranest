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

// KindContainerGone: the container no longer exists (Docker says 404, or the
// agent's list no longer has it). Someone removed it: the monitor is retired.
const KindContainerGone = "container_gone"

// ContainerGone is the observation for a container that no longer exists.
func ContainerGone(now time.Time, where string) Observation {
	return Observation{At: now, Outcome: OutcomeGone, Kind: KindContainerGone, Message: "El contenedor ya no existe " + where}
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
		o.Message = fmt.Sprintf("Se está reiniciando en bucle (último código de salida %d, %d reinicios en total)", st.ExitCode, in.RestartCount)
	case !st.Running && st.OOMKilled:
		o.Outcome, o.Kind = OutcomeFail, "oom"
		o.Message = "Parado: el sistema lo mató por falta de memoria (OOMKilled)"
	case !st.Running:
		o.Outcome, o.Kind = OutcomeFail, "container_stopped"
		status := st.Status
		if status == "" {
			status = "parado"
		}
		o.Message = fmt.Sprintf("El contenedor está %s (código de salida %d)", status, st.ExitCode)
	case restarts >= loopRestarts:
		o.Outcome, o.Kind = OutcomeFail, "restart_loop"
		o.Message = fmt.Sprintf("Se ha reiniciado %d veces en 10 minutos", restarts)
		if st.OOMKilled {
			o.Message += " (el último por falta de memoria)"
		}
	case st.Health == nil:
		o.Outcome, o.Message = OutcomeOK, "En marcha (sin healthcheck definido)"
	case st.Health.Status == "healthy":
		o.Outcome, o.Message = OutcomeOK, "En marcha y sano"
	case st.Health.Status == "starting":
		o.Outcome, o.Message = OutcomeDegraded, "Arrancando: el healthcheck aún no ha terminado"
	default:
		o.Outcome, o.Message = OutcomeFail, "Su healthcheck falla ("+st.Health.Status+")"
	}
	return o
}
