package pilot

import (
	"context"
	"encoding/json"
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

// Farranest's own card has no monitor, so the result does not claim one.
func TestAcceptedServiceWithoutMonitor(t *testing.T) {
	w := newWorld(t)
	w.doer.resp = map[string]string{"GET /api/v1/services?archived=1": `[{"id":1},{"id":2,"monitorId":7}]`}
	for id, want := range map[int64]string{1: "The service is on Overview", 2: "The service is on Overview with its monitor"} {
		undo, _ := json.Marshal(serviceRef{ServiceID: id})
		if _, got, err := verifyService(context.Background(), w.p, &Action{undo: undo}); got != want || err != nil {
			t.Errorf("%d: %q %v", id, got, err)
		}
	}
}
