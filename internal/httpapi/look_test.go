package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/review"
)

func TestLookTime(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	old := timeNow
	timeNow = func() time.Time { return now }
	defer func() { timeNow = old }()
	for in, want := range map[string]int64{
		"":                          0,
		"90m":                       now.Add(-90 * time.Minute).UnixMilli(),
		"2d":                        now.Add(-48 * time.Hour).UnixMilli(),
		"2026-05-10T10:00:00Z":      now.Add(-2 * time.Hour).UnixMilli(),
		"2026-05-10T12:00:00+02:00": now.Add(-2 * time.Hour).UnixMilli(),
		"1778407200000":             1778407200000,
	} {
		if got, ok := lookTime(in); !ok || got != want {
			t.Errorf("%q: %d %v, want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"yesterday", "-5m", "0s", "1778407200", "99999d", "9999999h", "d", "1969-01-01T00:00:00Z", "@0"} {
		if got, ok := lookTime(in); ok {
			t.Errorf("%q: %d", in, got)
		}
	}
}

func TestLookRoutes(t *testing.T) {
	c, host, local := newFleetServer(t)
	c.setup()
	read := c.newKey("reader", []string{"read"}, false)
	logs := c.newKey("looker", []string{"read", "logs"}, false)
	m := "/api/v1/machines/" + strconv.FormatInt(local, 10)
	web := "/api/v1/containers/" + strconv.FormatInt(local, 10) + "%3Aweb"
	for _, p := range []string{m + "/logs", m + "/processes", m + "/storage/usage?path=/srv", m + "/systemd/a.service", web + "/logs/search", web + "/detail", web + "/files", web + "/files/content?path=/x"} {
		if st, out := c.bearer(read, "GET", p, nil); st != 403 || out["required"] != "logs" {
			t.Errorf("%s without the logs permission: %d %v", p, st, out)
		}
	}
	if st, _ := c.bearer(logs, "POST", m+"/check", map[string]any{"type": "tcp", "target": "127.0.0.1:22"}); st != 403 {
		t.Errorf("check with a key that only reads: %d", st)
	}
	if st, _ := c.bearer(logs, "GET", web+"/logs/search?since=2d&q=boom&lines=50", nil); st != 200 || host.looked.Text != "boom" || host.looked.Lines != 50 || host.looked.Since == 0 {
		t.Errorf("%d %+v", st, host.looked)
	}
	if st, out := c.bearer(logs, "GET", web+"/logs/search?since=yesterday", nil); st != 400 || out["error"] != "invalid_time" {
		t.Errorf("%d %v", st, out)
	}
	if st, out := c.bearer(logs, "GET", web+"/detail", nil); st != 200 || out["restart"] != "always" {
		t.Errorf("%d %v", st, out)
	}
	if st, _ := c.bearer(logs, "GET", "/api/v1/machines/999/processes", nil); st != 404 {
		t.Errorf("unknown machine: %d", st)
	}
	for _, p := range []string{"/storage", "/systemd", "/ports"} {
		if st, _ := c.bearer(read, "GET", m+p, nil); st == 403 || st == 404 || st == 200 { // its agent is not connected
			t.Errorf("%s: %d", p, st)
		}
	}
}

// What a machine cannot or may not do reaches the person with its own code.
func TestLookErrors(t *testing.T) {
	c, _, _ := newFleetServer(t)
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		fleet.ErrLookOff:                  {403, "look_off"},
		fleet.ErrLookOld:                  {409, "look_old"},
		fleet.ErrLookArgs:                 {400, "invalid_look"},
		fleet.ErrLookSlow:                 {504, "look_slow"},
		fleet.ErrLookAnswer:               {502, "look_answer"},
		errors.New("docker: 404 no such"): {404, "not_found"},
	} {
		w := httptest.NewRecorder()
		c.srv.lookAnswer(w, nil, err)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != want.status || out["error"] != want.code {
			t.Errorf("%v: %d %v", err, w.Code, out)
		}
	}
}

func TestDiagnoseRoute(t *testing.T) {
	c, _, local := newFleetServer(t)
	c.setup()
	web := "/api/v1/diagnose?container=" + strconv.FormatInt(local, 10) + "%3Aweb"
	unread := func(out map[string]any) string { b, _ := json.Marshal(out["unread"]); return string(b) }
	st, out := c.bearer(c.newKey("reader", []string{"read"}, false), "GET", web, nil)
	if st != 200 || out["logs"] != nil || !strings.Contains(unread(out), "“logs” permission") {
		t.Errorf("without the logs permission: %d %v", st, out)
	}
	looker := c.newKey("looker", []string{"read", "logs"}, false)
	if st, out := c.bearer(looker, "GET", web, nil); st != 200 || out["abnormal"] == nil || strings.Contains(unread(out), "permission") {
		t.Errorf("%d %v", st, out)
	}
	if st, _ := c.bearer(c.newKey("mover", []string{"restart"}, false), "GET", web, nil); st != 403 {
		t.Errorf("without reading: %d", st)
	}
	for q, want := range map[string]int{"": 400, "?monitor=1&machine=1": 400, "?monitor=9999": 404, "?container=1%3Anothing": 404, "?machine=9999": 404, "?incident=9999": 404} {
		if st, out := c.bearer(looker, "GET", "/api/v1/diagnose"+q, nil); st != want {
			t.Errorf("%q: %d %v", q, st, out)
		}
	}
}

type stoppedWeb struct{ *fakeHost }

func (stoppedWeb) Snapshot(context.Context) ([]agentproto.Container, error) {
	return []agentproto.Container{{Name: "web", Image: "nginx", State: "exited", ExitCode: 137}}, nil
}

// A key that may only read is told that the container is down, although it may
// not know why.
func TestDiagnoseStoppedContainerWithoutLogs(t *testing.T) {
	var local int64
	c := newServerWith(t, func(ctx context.Context, s *Server) {
		s.Review = review.New(s.Store.DB, s.Hub)
		f := &fleet.Fleet{DB: s.Store.DB, Hub: s.Hub, Audit: s.Audit, Review: s.Review, Engine: s.Engine, Box: mustBox(), Log: s.Log, Host: stoppedWeb{&fakeHost{}}}
		if err := f.Start(ctx); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100 && len(f.Containers(0)) == 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		local, s.Fleet = f.LocalID(), f
	})
	c.setup()
	st, out := c.bearer(c.newKey("reader", []string{"read"}, false), "GET", "/api/v1/diagnose?container="+strconv.FormatInt(local, 10)+"%3Aweb", nil)
	if b, _ := json.Marshal(out["abnormal"]); st != 200 || !strings.Contains(string(b), "exited, exit code 137") {
		t.Errorf("%d %v", st, out)
	}
}
