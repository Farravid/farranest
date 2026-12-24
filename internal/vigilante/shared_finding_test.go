package vigilante

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/pilotgate"
)

// The watchdog's incident takes the action a finding of the house review already has on the
// same container. source is who asked first: with the watchdog's own (dev), the incident goes on.
func TestAnIncidentSharesTheActionOfAFinding(t *testing.T) {
	for _, source := range []string{"agent:watchdog", "agent:review"} {
		for _, end := range []string{"failed", "known"} {
			t.Run(source+" "+end, func(t *testing.T) {
				h := newWard(t, "ask")
				ctx := context.Background()
				h.v.DB.Exec(`DELETE FROM incidents WHERE id=2`)
				if _, err := h.v.DB.Exec(`INSERT INTO house_findings(id,kind,resource,name,level,title,detail,first_seen,last_seen) VALUES(1,'restarts','container:1:gluetun','gluetun',1,'x','x',0,0)`); err != nil {
					t.Fatal(err)
				}
				var shared int64
				if source == "agent:review" {
					d := h.p.Submit(ctx, pilotgate.Request{Action: pilotgate.RunbooksOnAlert, Target: "finding:1", Title: "Restart gluetun", Source: source, Escalate: true,
						Params: json.RawMessage(`{"runbookId":"restart","target":"1:gluetun","containerId":"1:gluetun","findingId":1}`)})
					shared = d.ID
				} else if end == "known" {
					t.Skip("no finding to know about")
				}
				h.v.Opened(ctx, 1)
				h.v.Flush(ctx)
				vs := For(ctx, h.v.DB, 1)
				if vs[0].ActionID == nil || shared != 0 && *vs[0].ActionID != shared {
					t.Fatalf("not shared: %+v", vs)
				}
				id := *vs[0].ActionID
				calls := h.calls
				if end == "known" {
					h.v.DB.Exec(`UPDATE house_findings SET known_at=1`)
				} else {
					h.v.DB.Exec(`UPDATE pilot_actions SET state='failed', verified_at=? WHERE id=?`, h.now.UnixMilli(), id)
					h.v.FollowUp(ctx, id)
				}
				*h.now = h.now.Add(settled + time.Minute)
				for range 12 {
					h.pass()
				}
				if h.calls == calls {
					t.Errorf("an hour later nobody has looked at the incident again: %+v, owned by %q", For(ctx, h.v.DB, 1), h.owned(1))
				}
			})
		}
	}
}
