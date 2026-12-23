package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agent"
	"github.com/farravid/farranest/internal/agentproto"
)

// lookPeer is an agent that answers with fn, and remembers what it was asked.
type lookPeer struct {
	asked []string
	args  any
	fn    func(ctx context.Context, name string, args any) (any, error)
}

func (p *lookPeer) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	p.asked, p.args = append(p.asked, name), args
	v, err := p.fn(ctx, name, args)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}
func (p *lookPeer) Stream(context.Context, string, any, func(agentproto.LogLine)) error { return nil }

func answers(v any) *lookPeer {
	return &lookPeer{fn: func(context.Context, string, any) (any, error) { return v, nil }}
}

func fails(err error) *lookPeer {
	return &lookPeer{fn: func(context.Context, string, any) (any, error) { return nil, err }}
}

func setContainers(f *Fleet, id int64, cs ...agentproto.Container) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ms[id].containers = cs
}

func webOf(id int64) string { return strconv.FormatInt(id, 10) + ":web" }

// Every read says why it could not be done, and an agent that cannot or may
// not do it is never asked.
func TestLookSaysWhyItCannot(t *testing.T) {
	on := []string{agentproto.FeatureLook}
	ctx := context.Background()
	reads := map[string]func(*Fleet, int64) error{
		"logs":      func(f *Fleet, id int64) error { _, err := f.LookLogs(ctx, id, agentproto.LookLogsArgs{}); return err },
		"processes": func(f *Fleet, id int64) error { _, err := f.LookProcesses(ctx, id); return err },
		"disk":      func(f *Fleet, id int64) error { _, err := f.LookDisk(ctx, id); return err },
		"usage":     func(f *Fleet, id int64) error { _, err := f.LookUsage(ctx, id, "/srv"); return err },
		"units":     func(f *Fleet, id int64) error { _, err := f.LookUnits(ctx, id, agentproto.LookUnitsArgs{}); return err },
		"unit":      func(f *Fleet, id int64) error { _, err := f.LookUnit(ctx, id, "a.service"); return err },
		"ports":     func(f *Fleet, id int64) error { _, err := f.LookPorts(ctx, id); return err },
		"container": func(f *Fleet, id int64) error { _, err := f.LookContainer(ctx, webOf(id)); return err },
		"files":     func(f *Fleet, id int64) error { _, err := f.LookFiles(ctx, webOf(id)); return err },
		"file":      func(f *Fleet, id int64) error { _, err := f.LookFile(ctx, webOf(id), "/a.yml"); return err },
	}
	for name, c := range map[string]struct {
		peer     Peer
		features []string
		want     error
		state    string
	}{
		"old agent":   {answers(nil), []string{agentproto.FeatureChecks}, ErrLookOld, checksOld},
		"turned off":  {answers(nil), []string{agentproto.FeatureLookOff}, ErrLookOff, checksDisabled},
		"offline":     {nil, on, ErrNotConnected, checksOffline},
		"no answer":   {fails(context.DeadlineExceeded), on, ErrLookSlow, checksReady},
		"dropped":     {fails(ErrNotConnected), on, ErrNotConnected, checksReady},
		"nonsense":    {answers([]int{1}), on, ErrLookAnswer, checksReady},
		"other shape": {answers("x"), on, ErrLookAnswer, checksReady},
	} {
		f, id := checkFleet(t, c.peer, c.features...)
		setContainers(f, id, agentproto.Container{Name: "web"})
		m, ok := f.Machine(id)
		if !ok || m.Look != c.state {
			t.Errorf("%s: look is %q", name, m.Look)
		}
		for read, fn := range reads {
			if err := fn(f, id); !errors.Is(err, c.want) {
				t.Errorf("%s, %s: %v", name, read, err)
			}
			if err := fn(f, 999); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s of an unknown machine: %v", read, err)
			}
		}
		if p, ok := c.peer.(*lookPeer); ok && (c.want == ErrLookOld || c.want == ErrLookOff) && len(p.asked) > 0 {
			t.Errorf("%s: it was asked %v", name, p.asked)
		}
	}
}

func TestLookRefusalIsTextFromOutside(t *testing.T) {
	f, id := checkFleet(t, fails(&RemoteError{"no\x1b[31m\u202e " + strings.Repeat("x", 9000)}), agentproto.FeatureLook)
	_, err := f.LookDisk(context.Background(), id)
	var le *LookError
	if !errors.As(err, &le) || strings.ContainsAny(le.Msg, "\x1b\u202e") || len(le.Msg) > 600 {
		t.Errorf("%T %.80v", err, err)
	}
}

// An agent may lie: what it sends is cut again, but a file keeps its length.
func TestLookAnswerIsCut(t *testing.T) {
	big := strings.Repeat("a: b\n", 40_000) // 200 KB, below a file's limit
	f, id := checkFleet(t, answers(agentproto.LookFile{Path: "/x", Content: big + "\x1b"}), agentproto.FeatureLook)
	setContainers(f, id, agentproto.Container{Name: "web"})
	got, err := f.LookFile(context.Background(), webOf(id), "/x")
	if err != nil || got.Content != big {
		t.Fatalf("%v, %d bytes of %d", err, len(got.Content), len(big))
	}
	f, id = checkFleet(t, answers(agentproto.LookFile{Content: strings.Repeat("x", 3*agentproto.MaxLookFile)}), agentproto.FeatureLook)
	setContainers(f, id, agentproto.Container{Name: "web"})
	if got, err = f.LookFile(context.Background(), webOf(id), "/x"); err != nil || len(got.Content) != 2*agentproto.MaxLookFile {
		t.Errorf("%v, %d bytes", err, len(got.Content))
	}
	lines := make([]agentproto.LookLine, agentproto.MaxLookLines+500)
	for i := range lines {
		lines[i] = agentproto.LookLine{Line: "l"}
	}
	lines[0].Line = strings.Repeat("y", 100_000)
	f, id = checkFleet(t, answers(agentproto.LookLogs{Lines: lines}), agentproto.FeatureLook)
	l, err := f.LookLogs(context.Background(), id, agentproto.LookLogsArgs{Source: "system"})
	if err != nil || len(l.Lines) != agentproto.MaxLookLines || len(l.Lines[0].Line) > maxReportText {
		t.Errorf("%v, %d lines", err, len(l.Lines))
	}
}

func TestLookNamesContainers(t *testing.T) {
	const cid = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	f, id := checkFleet(t, answers(agentproto.LookProcesses{ByCPU: []agentproto.LookProcess{{PID: 1, Container: cid}, {PID: 2, Container: strings.Repeat("f", 64)}, {PID: 3}}}), agentproto.FeatureLook)
	setContainers(f, id, agentproto.Container{ID: cid, Name: "web"})
	p, err := f.LookProcesses(context.Background(), id)
	if err != nil || p.ByCPU[0].Container != "web" || p.ByCPU[1].Container != "ffffffffffff" || p.ByCPU[2].Container != "" || p.Blocked == nil {
		t.Errorf("%v %+v", err, p)
	}
}

func TestLookPortsBelongToTheirContainer(t *testing.T) {
	f, id := checkFleet(t, answers(agentproto.LookPorts{Ports: []agentproto.LookPort{
		{Proto: "tcp", Port: 8080, PID: 9, Process: "docker-proxy", Unit: "docker.service"},
		{Proto: "tcp", Port: 22, PID: 5, Process: "sshd"},
		{Proto: "tcp", Port: 9000, PID: 7, Process: "python3"},
	}}), agentproto.FeatureLook)
	setContainers(f, id, agentproto.Container{Name: "web", Ports: []string{"8080/tcp"}}, agentproto.Container{Name: "dns", Ports: []string{"53/udp"}})
	got, err := f.LookPorts(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, p := range got.Ports {
		s = append(s, p.Proto+" "+p.Process+" "+p.Container)
	}
	if want := []string{"tcp sshd ", "udp  dns", "tcp docker-proxy web", "tcp python3 "}; !slices.Equal(s, want) {
		t.Errorf("%q", s)
	}
}

// ownDocker is the Docker of the hub's own host.
type ownDocker struct {
	HostDocker
	searched agentproto.LookLogsArgs
	inside   chan struct{} // told when a search begins, if set; it then waits for free
	free     chan struct{}
}

func (d *ownDocker) Search(_ context.Context, q agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
	if d.inside != nil {
		d.inside <- struct{}{}
		<-d.free
		return agentproto.LookLogs{Lines: []agentproto.LookLine{}}, nil
	}
	d.searched = q
	return agentproto.LookLogs{Lines: []agentproto.LookLine{}}, nil
}
func (d *ownDocker) Detail(_ context.Context, name string) (*agentproto.LookContainer, error) {
	return &agentproto.LookContainer{Name: name}, nil
}
func (d *ownDocker) Declared(context.Context, string) (compose, mounts []string, err error) {
	return []string{"/srv/web/compose.yml"}, []string{"/srv/web/config"}, nil
}

// On its own host the hub reads Docker by itself, and tells the agent what the
// app declares. The owner's allow.look: false rules there too.
func TestLookOnTheHubsHost(t *testing.T) {
	ctx := context.Background()
	p := answers(agentproto.LookFiles{})
	f, id := checkFleet(t, p, agentproto.FeatureLook)
	d := &ownDocker{}
	f.Host = d
	f.mu.Lock()
	f.ms[id].local = true
	f.mu.Unlock()
	ref := webOf(id)
	if _, err := f.LookContainerLogs(ctx, ref, agentproto.LookLogsArgs{Text: "boom", Unit: "a.service"}); err != nil || d.searched.Container != "web" || d.searched.Lines != 200 || d.searched.Unit != "" {
		t.Errorf("%v %+v", err, d.searched)
	}
	for _, q := range []agentproto.LookLogsArgs{{Lines: 9999}, {Lines: -1}, {Since: 5, Until: 2}, {Priority: "err"}, {Boot: "previous"}, {Text: strings.Repeat("x", 201)}} {
		if _, err := f.LookContainerLogs(ctx, ref, q); !errors.Is(err, ErrLookArgs) {
			t.Errorf("%+v: %v", q, err)
		}
	}
	if c, err := f.LookContainer(ctx, ref); err != nil || c.Name != "web" || c.Mounts == nil || c.Events == nil {
		t.Errorf("%v %+v", err, c)
	}
	if len(p.asked) > 0 {
		t.Errorf("the agent was asked %v", p.asked)
	}
	if _, err := f.LookFiles(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if q := p.args.(agentproto.LookFilesArgs); q.Container != "web" || len(q.Compose) != 1 || len(q.Mounts) != 1 {
		t.Errorf("%+v", q)
	}
	f.mu.Lock()
	f.ms[id].features = []string{agentproto.FeatureLookOff}
	f.mu.Unlock()
	d.searched, p.asked = agentproto.LookLogsArgs{}, nil
	_, err1 := f.LookContainerLogs(ctx, ref, agentproto.LookLogsArgs{})
	_, err2 := f.LookContainer(ctx, ref)
	_, err3 := f.LookFiles(ctx, ref)
	if !errors.Is(err1, ErrLookOff) || !errors.Is(err2, ErrLookOff) || !errors.Is(err3, ErrLookOff) || d.searched.Source != "" || len(p.asked) > 0 {
		t.Errorf("turned off: %v, %v, %v", err1, err2, err3)
	}
}

// After a restart the hub does not know yet what the owner of its own host
// allows: it waits for the agent instead of assuming.
func TestLookOnTheHubsHostWaitsForItsAgent(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, version string
		peer          Peer
		want          error
	}{
		{"not connected yet", "1.2.3", nil, ErrNotConnected},
		{"no agent ever", "", nil, nil},
		{"an old agent", "1.2.3", answers(nil), nil},
	} {
		f, id := checkFleet(t, nil)
		d := &ownDocker{}
		f.Host = d
		f.mu.Lock()
		m := f.ms[id]
		m.local, m.version, m.features, m.peer = true, c.version, nil, c.peer
		f.mu.Unlock()
		_, err1 := f.LookContainerLogs(ctx, webOf(id), agentproto.LookLogsArgs{})
		_, err2 := f.LookContainer(ctx, webOf(id))
		if !errors.Is(err1, c.want) || !errors.Is(err2, c.want) || (d.searched.Source == "") != (c.want != nil) {
			t.Errorf("%s: %v, %v, asked %+v", c.name, err1, err2, d.searched)
		}
	}
}

// Like the agent, the hub reads two logs at once and no more.
func TestLookOnTheHubsHostTwoAtOnce(t *testing.T) {
	f, id := checkFleet(t, answers(nil), agentproto.FeatureLook)
	d := &ownDocker{inside: make(chan struct{}, 3), free: make(chan struct{})}
	f.Host = d
	f.mu.Lock()
	f.ms[id].local = true
	f.mu.Unlock()
	search := func() error {
		_, err := f.LookContainerLogs(context.Background(), webOf(id), agentproto.LookLogsArgs{})
		return err
	}
	done := make(chan error, 3)
	for range 2 {
		go func() { done <- search() }()
		<-d.inside
	}
	go func() { done <- search() }()
	select {
	case <-d.inside:
		t.Error("a third search began")
	case err := <-done:
		var le *LookError
		if !errors.As(err, &le) || !strings.Contains(le.Msg, "busy") {
			t.Errorf("the third: %v", err)
		}
		done <- nil
	}
	close(d.free)
	for range 3 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if err := search(); err != nil {
		t.Errorf("after them: %v", err)
	}
}

// The agent's own code behind the hub: what one asks, the other understands.
func TestLookWithTheRealAgent(t *testing.T) {
	a := &agent.Agent{Cfg: &agent.Config{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	p := &lookPeer{fn: func(ctx context.Context, name string, args any) (any, error) {
		m := agentproto.Msg("cmd", args)
		m.Name = name
		var r agentproto.Message
		a.Handle(ctx, m, func(x agentproto.Message) { r = x })
		if r.Error != "" {
			return nil, &RemoteError{r.Error}
		}
		return r.Data, nil
	}}
	f, id := checkFleet(t, p, agentproto.FeatureLook)
	if v, err := f.LookProcesses(context.Background(), id); err != nil || v.Total == 0 || len(v.ByMemory) == 0 {
		t.Errorf("%v %+v", err, v)
	}
	if _, err := f.LookUnit(context.Background(), id, "--version"); err == nil || err.Error() != "invalid unit name" {
		t.Error(err)
	}
	off := false
	a.Cfg.Allow.Look = &off // the hub was not told: the agent refuses by itself
	if _, err := f.LookDisk(context.Background(), id); err == nil || !strings.Contains(err.Error(), "allow.look") {
		t.Error(err)
	}
}

func TestCheckFromOnce(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Method != "GET" {
			t.Errorf("%s", r.Method)
		}
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/reboot", http.StatusFound)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	f, id := checkFleet(t, realAgent(true), agentproto.FeatureChecks, agentproto.FeatureLookOff)
	if r, err := f.CheckFrom(ctx, id, CheckOnce{Type: "http", Target: srv.URL + "/health"}); err != nil || r.Outcome != "ok" || hits != 1 {
		t.Errorf("%v %+v", err, r)
	}
	hits = 0
	if r, err := f.CheckFrom(ctx, id, CheckOnce{Type: "http", Target: srv.URL + "/"}); err != nil || r.Outcome != "ok" || !strings.Contains(r.Message, "302") || hits != 1 {
		t.Errorf("a redirect: %v %+v, %d requests", err, r, hits)
	}
	for _, q := range []CheckOnce{
		{Type: "http", Target: srv.URL + "/?restart=1"},
		{Type: "http", Target: strings.Replace(srv.URL, "//", "//sam:pw@", 1)},
		{Type: "http", Target: "file:///etc/hostname"},
		{Type: "push", Target: srv.URL}, {Type: "docker", Target: "web"}, {Type: "", Target: ""},
		{Type: "tcp", Target: "127.0.0.1:22", Timeout: 60},
		{Type: "http", Target: srv.URL + "/" + strings.Repeat("x", 3000)},
	} {
		if r, err := f.CheckFrom(ctx, id, q); !errors.Is(err, ErrLookArgs) {
			t.Errorf("%.80v: %v %+v", q, err, r)
		}
	}
	if hits != 1 {
		t.Errorf("%d requests", hits)
	}
	if _, err := f.CheckFrom(ctx, 999, CheckOnce{Type: "http", Target: srv.URL}); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	// An older agent would follow redirects, so it gets no web address.
	f, id = checkFleet(t, realAgent(true), agentproto.FeatureChecks)
	if _, err := f.CheckFrom(ctx, id, CheckOnce{Type: "http", Target: srv.URL}); !errors.Is(err, ErrLookOld) || hits != 1 {
		t.Errorf("an old agent: %v, %d requests", err, hits)
	}
	if r, err := f.CheckFrom(ctx, id, CheckOnce{Type: "tcp", Target: strings.TrimPrefix(srv.URL, "http://")}); err != nil || r.Outcome != "ok" {
		t.Errorf("an old agent, tcp: %v %+v", err, r)
	}
	f, id = checkFleet(t, realAgent(true), agentproto.FeatureChecksOff, agentproto.FeatureLook)
	if r, err := f.CheckFrom(ctx, id, CheckOnce{Type: "http", Target: srv.URL}); err != nil || r.Outcome != "inconclusive" || !strings.Contains(r.Message, "checks.enabled") || hits != 1 {
		t.Errorf("not allowed: %v %+v", err, r)
	}
}
