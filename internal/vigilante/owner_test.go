package vigilante

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentloop"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/perfiles"
	"github.com/farravid/farranest/internal/pilot"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
)

// ward is a vigilante and a pilot over one database. Its model always asks
// to restart gluetun, which sonarr (1) and radarr (2) depend on.
type ward struct {
	*doer
	v        *Vigilante
	p        *pilot.Pilot
	now      *time.Time
	unread   bool   // the next read of an incident fails
	thinking func() // what happens while the model thinks, once
	down     bool   // the model does not answer
	calls    int
}

func (h *ward) Do(ctx context.Context, c caller.Caller, method, path string, body any, hd map[string]string) (int, json.RawMessage, error) {
	if method != "GET" {
		return 200, json.RawMessage(`{"id":1}`), nil
	}
	if strings.HasPrefix(path, "/api/v1/incidents/") {
		if h.unread {
			h.unread = false
			return 500, nil, nil
		}
		st, raw, err := h.doer.Do(ctx, c, method, path, body, hd)
		var id int64
		fmt.Sscanf(path, "/api/v1/incidents/%d", &id)
		var ended bool
		if h.v.DB.QueryRow(`SELECT ended_at IS NOT NULL FROM incidents WHERE id=?`, id).Scan(&ended); ended {
			raw = json.RawMessage(strings.Replace(string(raw), `"endedAt":null`, `"endedAt":"2026-01-01T00:00:00Z"`, 1))
		}
		return st, raw, err
	}
	return h.doer.Do(ctx, c, method, path, body, hd)
}

func (h *ward) Run(ctx context.Context, c perfiles.Call) (perfiles.Reply, error) {
	h.calls++
	if h.down {
		return perfiles.Reply{}, &agentloop.Failure{Why: "unreachable", Err: errors.New("connection refused")}
	}
	req, err := c.Act("run_runbook", map[string]any{"runbookId": "restart", "target": "gluetun"})
	if h.thinking != nil {
		h.thinking()
		h.thinking = nil
	}
	r := perfiles.Reply{Text: `{"summary":"s","cause":"c","confidence":"high"}`}
	if err != nil {
		return r, nil
	}
	req.Source, req.Escalate = "agent:watchdog", true
	d := h.p.Submit(ctx, req)
	r.Action, r.ActionID = req.Title, d.ID
	return r, nil
}

func (h *ward) Correct(context.Context, perfiles.Correction) {}

func newWard(t *testing.T, mode string) *ward {
	v, _, now := setup(t)
	h := &ward{doer: v.Doer.(*doer), v: v, now: now}
	hub := events.NewHub()
	set := settings.DefaultPilot()
	set.Paused, set.UseAI, set.MaxPerHour = false, false, 100
	set.Policies["runbooks.on_alert"] = mode
	h.p = &pilot.Pilot{DB: v.DB, Doer: h, Review: review.New(v.DB, hub), Audit: audit.New(v.DB, hub),
		Settings: func() settings.Pilot { return set }, Now: func() time.Time { return *now }, Defer: v.Defer}
	h.p.Init()
	v.Doer, v.Agents, v.MaxPerHour = h, h, 100
	v.DB.Exec(`DELETE FROM incidents WHERE id=3`)
	return h
}

// pass is five minutes of the hub: the loops of the vigilante and the pilot.
func (h *ward) pass() {
	ctx := context.Background()
	h.v.Flush(ctx)
	h.v.Retry(ctx)
	// What the pilot does every 15 s with the closed ones: any request on an
	// incident does it too.
	h.p.Decide(ctx, pilotgate.Request{Action: pilotgate.RunbooksOnAlert, Params: json.RawMessage(`{"incidentId":-1}`), Target: "none"})
	h.v.DB.Exec(`DELETE FROM pilot_actions WHERE target='none'`)
	*h.now = h.now.Add(5 * time.Minute)
}

func (h *ward) set(id int64, open bool) {
	if open {
		h.v.DB.Exec(`UPDATE incidents SET ended_at=NULL WHERE id=?`, id)
		return
	}
	h.v.DB.Exec(`UPDATE incidents SET ended_at=? WHERE id=?`, h.now.UnixMilli(), id)
	// The pilot's check of what it did: the alert closed.
	h.v.DB.Exec(`UPDATE pilot_actions SET state='done', verified_at=? WHERE state='verifying' AND json_extract(params,'$.incidentId')=?`, h.now.UnixMilli(), id)
}

// owned says who has an open incident: a diagnosis, an action or a written end.
func (h *ward) owned(id int64) string {
	vs := For(context.Background(), h.v.DB, id)
	if len(vs) == 0 {
		return ""
	}
	d := vs[len(vs)-1]
	var live, tried int
	h.v.DB.QueryRow(`SELECT count(*) FROM pilot_actions a JOIN incident_diagnoses d ON d.action_id=a.id JOIN incidents i ON i.id=json_extract(a.params,'$.incidentId')
		WHERE d.incident_id=? AND (a.state IN ('awaiting','applying','verifying') AND i.ended_at IS NULL OR a.verified_at>=?)`, id, h.now.Add(-settled).UnixMilli()).Scan(&live)
	h.v.DB.QueryRow(`SELECT count(*) FROM pilot_actions a JOIN incident_diagnoses d ON d.action_id=a.id WHERE d.incident_id=? AND d.kind=? AND a.state='failed'`, id, kindFollow).Scan(&tried)
	var asks bool
	h.v.DB.QueryRow(`SELECT retry_at IS NOT NULL FROM incident_diagnoses WHERE incident_id=? AND kind=?`, id, d.Kind).Scan(&asks)
	switch {
	case live > 0:
		return "action"
	case tried > 0: // the pilot told a person
		return "end"
	case d.State == "done" && d.Action == "" && !asks: // its diagnosis, for a person
		return "end"
	case d.State == "pending" && h.now.Sub(d.At) < 10*time.Minute, d.State == "failed" && d.RetryAt != nil:
		return "diagnosis"
	case d.Error == errOver:
		return "end"
	}
	return ""
}

// An open incident always has somebody: whatever was going on when it closed
// and opened again, alone or with another that asked for the same, and however
// many times. The model is not asked without end.
func TestNoOpenIncidentIsLeftAlone(t *testing.T) {
	for _, mode := range []string{"ask", "auto"} {
		for _, when := range []string{"queued", "thinking", "acted", "failed", "unread", "not kept", "model down"} {
			for _, shared := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, shared %v", mode, when, shared), func(t *testing.T) {
					h := newWard(t, mode)
					ctx := context.Background()
					ids := []int64{1}
					if h.v.Opened(ctx, 1); shared {
						h.v.Opened(ctx, 2)
						ids = append(ids, 2)
					} else {
						h.v.DB.Exec(`DELETE FROM incidents WHERE id=2`)
					}
					check := func(at string) {
						t.Helper()
						for _, id := range ids {
							var open bool
							h.v.DB.QueryRow(`SELECT ended_at IS NULL FROM incidents WHERE id=?`, id).Scan(&open)
							if open && h.owned(id) == "" {
								var acts string
								h.v.DB.QueryRow(`SELECT group_concat(id||' '||state||' '||coalesce(result,'')) FROM pilot_actions`).Scan(&acts)
								t.Fatalf("%s: incident %d is nobody's: %+v; actions %s", at, id, For(ctx, h.v.DB, id), acts)
							}
						}
					}
					switch when {
					case "queued":
						h.set(1, false)
					case "thinking":
						h.thinking = func() { h.set(1, false) }
					case "unread":
						h.unread = true
					case "not kept":
						h.v.DB.Exec(`CREATE TRIGGER busy BEFORE UPDATE ON incident_diagnoses WHEN NEW.state='done' BEGIN SELECT RAISE(ABORT,'busy'); END`)
					case "model down":
						h.down = true
					}
					h.pass()
					if when == "failed" {
						h.v.DB.Exec(`UPDATE pilot_actions SET state='failed', verified_at=?`, h.now.UnixMilli())
					}
					h.down = false
					h.v.DB.Exec(`DROP TRIGGER IF EXISTS busy`)
					check("at first")
					for round := range 12 {
						h.set(1, false)
						h.pass()
						check(fmt.Sprintf("round %d, closed", round))
						h.set(1, true)
						h.pass()
						h.pass()
						check(fmt.Sprintf("round %d, open again", round))
					}
					// The first diagnosis and its follow-up, each asked again
					// maxReopened times, and the retry of the one that failed.
					if limit := len(ids) * (2*(1+maxReopened) + 1); h.calls == 0 || h.calls > limit {
						t.Fatalf("the model was asked %d times, limit %d", h.calls, limit)
					}
				})
			}
		}
	}
}

// The remedy of a job ends well and its alert waits for the job's next run:
// there is nothing to look at again.
func TestAJobWaitsForItsNextRun(t *testing.T) {
	h := newWard(t, "auto")
	h.v.DB.Exec(`UPDATE monitors SET config='{"type":"job"}' WHERE id=10`)
	h.v.DB.Exec(`INSERT INTO pilot_actions(id,action,target,title,source,mode,state,created_at,params) VALUES(7,?,'incident:1','x','agent:watchdog','auto','done',0,'{"incidentId":1,"monitorId":10,"taskId":3}')`, pilotgate.RunbooksOnAlert)
	h.v.DB.Exec(`INSERT INTO incident_diagnoses(incident_id,kind,state,at,action_id) VALUES(1,?,'done',0,7)`, kindFirst)
	if h.pass(); h.calls != 0 {
		t.Fatalf("asked %d times", h.calls)
	}
}
