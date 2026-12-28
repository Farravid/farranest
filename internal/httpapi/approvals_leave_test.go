package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/dockerapi"
)

// The person closes the phone while what they approved is still running.
func TestApprovedActionSurvivesTheDeciderLeaving(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leave()
		select {
		case <-r.Context().Done():
		case <-time.After(200 * time.Millisecond):
		}
		w.Write([]byte(`{}`))
	}))
	defer docker.Close()
	c.srv.Prune = dockerapi.New(docker.URL)
	tok := c.newKey("hermes", []string{"read", "destructive"}, false)
	_, out := c.bearer(tok, "POST", fmt.Sprintf("/api/v1/machines/%d/docker/prune", local), map[string]any{"what": "images"})
	id := int64(out["approval"].(map[string]any)["id"].(float64))
	a, err := c.srv.decideApproval(ctx, id, "approve", "admin")
	if err != nil || a.Status != "approved" {
		t.Fatalf("%v %+v", err, a)
	}
}
