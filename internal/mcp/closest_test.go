package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/caller"
)

type fixed map[string]string

func (f fixed) Do(_ context.Context, _ caller.Caller, _, path string, _ any, _ map[string]string) (int, json.RawMessage, error) {
	if b, ok := f[path]; ok {
		return 200, json.RawMessage(b), nil
	}
	return 404, json.RawMessage(`{"error":"not_found","message":"That does not exist"}`), nil
}

// An error of a call says what to write instead.
func TestErrorsTeach(t *testing.T) {
	s := &Server{Doer: fixed{
		"/api/v1/containers":       `[{"id":"1:jellyfin","name":"jellyfin","machineId":1},{"id":"2:immich-server","name":"immich-server","machineId":2}]`,
		"/api/v1/machines":         `[{"id":1,"name":"atlas"},{"id":2,"name":"borea"}]`,
		"/api/v1/machines/1/units": `[{"name":"ollama.service"},{"name":"nginx.service"}]`,
	}}
	for _, c := range []struct {
		name, args string
		want       []string
	}{
		{"get_container_logs", `{}`, []string{"Unknown tool: get_container_logs", "Did you mean container_logs"}},
		{"container_logs", `{"name":"jellyfin"}`, []string{`unknown argument "name"`, "container (required)", "lines", "query"}},
		{"container_logs", `{"container":"1:jellyfin","line":5}`, []string{`unknown argument "line"`, "Did you mean lines"}},
		{"container_logs", `{}`, []string{`missing argument "container" (string)`, "list_containers"}},
		{"container_logs", `{"container":7}`, []string{"container must be text, not the number 7"}},
		{"container_logs", `{"container":"1:jellyfin","lines":9000}`, []string{"lines is 9000", "between 1 and 2000"}},
		{"container_logs", `{"container":"1:jellyfin","lines":"many"}`, []string{"lines must be a whole number, not text"}},
		{"container_logs", `{"container":"1:immich"}`, []string{"Error 404", "Did you mean 2:immich-server?"}},
		{"unit_logs", `{"machineId":1,"unit":"olama.service"}`, []string{"Error 404", "ollama.service"}},
		{"unit_logs", `{"machineId":9,"unit":"ollama.service"}`, []string{"Error 404", "1 (atlas), 2 (borea)"}},
	} {
		var args map[string]any
		json.Unmarshal([]byte(c.args), &args)
		res, err := s.Invoke(context.Background(), caller.System("read", "logs"), c.name, args)
		got := res.Text
		if err != nil {
			got = err.Error()
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s %s: %q does not say %q", c.name, c.args, got, w)
			}
		}
		if strings.Contains(got, "idempotencyKey") {
			t.Errorf("%s: %q", c.name, got)
		}
	}
	// A tool this caller cannot use is not suggested.
	if _, err := s.Invoke(context.Background(), caller.System("read"), "restart_containers", nil); err == nil || strings.Contains(err.Error(), "restart_container,") || strings.Contains(err.Error(), "restart_container?") {
		t.Errorf("%v", err)
	}
}

// The MCP endpoint takes a megabyte of name.
func TestHugeName(t *testing.T) {
	s, huge := &Server{Doer: fixed{}}, strings.Repeat("x", 1_000_000)
	for name, args := range map[string]map[string]any{huge: nil, "list_services": {huge: 1}} {
		at := time.Now()
		_, err := s.Invoke(context.Background(), caller.System("read"), name, args)
		if err == nil || len(err.Error()) > 1000 || time.Since(at) > time.Second {
			t.Errorf("%.20s: an error of %d bytes in %s", name, len(err.Error()), time.Since(at))
		}
	}
}
