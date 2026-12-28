package httpapi

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/uptime"
)

// Deleting a monitor leaves none depending on it, and undoing that puts the
// dependency back where it was.
func TestDeletingAMonitorDetachesItsDependents(t *testing.T) {
	c := newServer(t)
	c.setup()
	a := newAssistant(c)
	add := func(name string, parents ...int64) int64 {
		v, err := c.srv.Engine.Create(context.Background(), uptime.Config{Name: name, Type: "ping", Target: "192.0.2.1", ParentIDs: parents})
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	router, sw := add("Router"), add("Switch")
	nas := add("NAS", router, sw)
	parents := func() string { return fmt.Sprint(a.do("get_monitor", map[string]any{"monitorId": nas})["parentIds"]) }
	before := parents()

	key := c.newKey("hermes", []string{"read", "admin", "destructive"}, false)
	status, asked := c.bearer(key, "DELETE", fmt.Sprintf("/api/v1/monitors/%d", router), nil)
	if status != 202 || !strings.Contains(fmt.Sprint(asked), "NAS") {
		t.Errorf("the approval should name the dependents: %d %v", status, asked)
	}
	if resp, _ := c.do("DELETE", fmt.Sprintf("/api/v1/monitors/%v", router), nil, true); resp.StatusCode != 204 {
		t.Fatal(resp.StatusCode)
	}
	if want := fmt.Sprint([]any{sw}); parents() != want {
		t.Fatalf("parents after deleting: %s, want %s", parents(), want)
	}
	a.undo(fmt.Sprintf("monitor:%v", router))
	if got := parents(); got != before || !slices.Contains(c.srv.Engine.Dependents(router), "NAS") {
		t.Fatalf("parents after undoing: %s, want %s", got, before)
	}
}
