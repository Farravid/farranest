package pilot

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// What the configuration file manages is not the pilot's to tune or archive.
func TestPilotLeavesManagedMonitorsAlone(t *testing.T) {
	w := newWorld(t)
	old := w.now.Add(-48 * time.Hour)
	var incidents string
	for i := range 6 {
		at := w.now.Add(-time.Duration(i+1) * time.Hour)
		incidents += fmt.Sprintf(`,{"id":%d,"monitorId":5,"startedAt":%q,"endedAt":%q}`, i+1, at.Format(time.RFC3339), at.Add(time.Minute).Format(time.RFC3339))
	}
	proposals := func(key string) int {
		w.doer.resp = map[string]string{
			"GET /api/v1/monitors?all=1": fmt.Sprintf(`[{"id":5,"name":"Web","type":"http","retries":2,"status":"up"%s},
				{"id":6,"name":"App","type":"docker","target":"app","status":"retired","statusSince":%q%s}]`, key, old.Format(time.RFC3339), key),
			"GET /api/v1/incidents":  "[" + incidents[1:] + "]",
			"GET /api/v1/services":   `[]`,
			"GET /api/v1/containers": `[{"id":"1:other","name":"other"}]`,
		}
		ctx := context.Background()
		return len(w.p.detectTune(ctx)) + len(w.p.detectGone(ctx))
	}
	if n := proposals(""); n != 2 {
		t.Fatalf("%d proposals for monitors of the web, want 2", n)
	}
	if n := proposals(`,"configKey":"x"`); n != 0 {
		t.Errorf("%d proposals for managed monitors", n)
	}
}
