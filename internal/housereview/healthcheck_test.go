package housereview

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

func TestHealthcheckLinesAreNotErrors(t *testing.T) {
	const line = `[error] %s - "GET %s HTTP/1.1" %d 512`
	own := fmt.Sprintf(line, "127.0.0.1:41022", "/mcp", 406)
	for name, c := range map[string]struct {
		line   string // what the log repeats, besides what the checks leave
		change func(*agentproto.LookHealth)
		silent bool // the checks leave nothing in the log
		want   bool
	}{
		"its own 406":               {line: own},
		"in JSON":                   {line: `{"level":"error","remote_ip":"::1","uri":"/mcp","size":512,"status":406}`},
		"a 5xx":                     {line: fmt.Sprintf(line, "127.0.0.1:41022", "/mcp", 502), want: true},
		"a 4xx of someone else":     {line: fmt.Sprintf(line, "192.0.2.7:41022", "/mcp", 406), want: true},
		"through a proxy":           {line: own + " forwarded for 192.0.2.7", want: true},
		"another path":              {line: fmt.Sprintf(line, "127.0.0.1:41022", "/mcp/login", 406), want: true},
		"nobody says who asked":     {line: `error: GET /mcp 406`, want: true},
		"the check fails":           {line: own, change: func(h *agentproto.LookHealth) { h.Status = "unhealthy" }, want: true},
		"a check failed with it":    {line: own, change: func(h *agentproto.LookHealth) { h.Checks[1].ExitCode = 1 }, want: true},
		"the check gets no 4xx":     {line: own, silent: true, want: true},
		"it asks for nothing known": {line: own, change: func(h *agentproto.LookHealth) { h.Test = "node healthcheck.js" }, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.house.Containers[0].Health = p("healthy")
			h := &agentproto.LookHealth{Status: "healthy", Test: "curl -s http://localhost:8080/mcp || exit 1"}
			for i := range 3 {
				ago := time.Duration(3-i) * time.Minute
				h.Checks = append(h.Checks, agentproto.LookHealthCheck{At: f.now.Add(-ago).Format(time.RFC3339Nano)})
				if !c.silent {
					f.lines("1:web", "", own, ago-time.Second)
				}
			}
			if c.change != nil {
				c.change(h)
			}
			f.Health = func(context.Context, string) (*agentproto.LookHealth, error) { return h, nil }
			f.lines("1:web", "", "started", 5*day)
			f.lines("1:web", "", c.line, time.Hour, 2*time.Hour, 3*time.Hour)
			// The agent quotes it too: its word does not count more than the check's.
			f.model.also = []also{{Kind: LogErrors, Container: "1:web", Quote: c.line, Why: "x"}, {Kind: BrokenConnection, Container: "1:web", Quote: c.line, Why: "x"}}
			f.review()
			if _, got := f.open()["log_errors container:1:web"]; got != c.want {
				t.Errorf("log_errors: %v, want %v", got, c.want)
			}
			if _, got := f.open()["broken_connection container:1:web"]; got && !c.want {
				t.Error("told as a broken connection")
			}
		})
	}
	t.Run("its healthcheck can't be read", func(t *testing.T) {
		f := newFixture(t)
		f.house.Containers[0].Health = p("healthy")
		f.Health = func(context.Context, string) (*agentproto.LookHealth, error) { return nil, errors.New("no answer") }
		f.lines("1:web", "", "started", 5*day)
		f.lines("1:web", "", own, time.Hour, 2*time.Hour, 3*time.Hour)
		if f.review(); len(f.open()) != 1 {
			t.Errorf("%v", f.open())
		}
	})
}
