package fleet

import (
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/uptime"
)

// Every message the fleet writes for people must have a Spanish form.
func TestMessagesHaveSpanish(t *testing.T) {
	now := time.Now()
	run := agentproto.JobRun{ID: "1", Start: now.Add(-7 * time.Hour).UnixMilli(), End: now.Add(-7*time.Hour + 40*time.Minute).UnixMilli(), Result: "failed", Message: "exit"}
	msgs := []string{
		JobObservation(agentproto.Job{Runs: []agentproto.JobRun{run}}, now, time.Time{}).Message,
		JobObservation(agentproto.Job{Next: now.Add(time.Hour).UnixMilli()}, now, time.Time{}).Message,
		ThresholdObservation(uptime.Config{Metric: "disk", Window: 5, Above: 90, Target: "sda"}, 95, 1, true, now).Message,
		SmartObservation(agentproto.SmartDisk{Health: "failed"}, nil, now).Message,
		ValidateTask(agentproto.TaskDef{Name: "BAD"}).Error(),
		validatePlan(&agentproto.BackupPlan{}).Error(),
		ruleReview("despues", "result failed.\n").Text,
	}
	for _, m := range msgs {
		if es := l10n.Translate(l10n.ES, m); es == m {
			t.Errorf("no Spanish for %q", m)
		}
		if strings.Contains(l10n.Translate(l10n.EN, m), "%!") {
			t.Errorf("bad format in %q", m)
		}
	}
}
