package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/redact"
)

// What Farranest reads of one container to find out why it fails. The agent
// uses it on its machine and the hub on its own, so both hide the same.

const (
	searchTail    = 50_000  // lines looked through when Docker can't filter
	maxAnswer     = 1 << 20 // bytes of lines returned
	maxLookEvents = 200
)

var searchBytes int64 = 32 << 20 // read of one log at a time

// Search returns the newest log lines that match.
func Search(ctx context.Context, c *dockerapi.Client, a agentproto.LookLogsArgs) (agentproto.LookLogs, error) {
	out := agentproto.LookLogs{Lines: []agentproto.LookLine{}}
	if a.Priority != "" || a.Boot != "" {
		return out, errors.New("a container's log has no priority nor boot: use the text and the times")
	}
	var since, until time.Time
	if a.Since > 0 {
		since = time.UnixMilli(a.Since)
	}
	if a.Until > 0 {
		until = time.UnixMilli(a.Until)
	}
	tail := a.Lines + 1 // one more tells whether there are older ones
	if a.Text != "" || a.Until > 0 {
		tail = searchTail
	}
	read := func(tail int) *logRead { return readLog(ctx, c, a, since, until, tail) }
	r := read(tail)
	// Docker gives the oldest first, so what a cut loses is the newest, which is
	// what tells most. How many lines fit is known now: ask for fewer.
	kept := false
	for next, tries := r, 0; next.cut && next.seen > 1 && tries < 4; tries++ {
		if next = read(next.seen / 2); next.err != nil {
			break
		}
		if !next.cut && next.seen > 0 {
			r, kept = next, true
		}
	}
	if r.err != nil && len(r.ring) == 0 {
		return out, r.err
	}
	lines, dropped := append(r.ring[r.at:len(r.ring):len(r.ring)], r.ring[:r.at]...), r.dropped
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		if size += len(lines[i].Line); size > maxAnswer {
			lines, dropped = lines[i+1:], true
			break
		}
	}
	out.Lines = append(out.Lines, lines...)
	out.Truncated = dropped || kept || r.cut || r.err != nil
	switch {
	case kept:
		out.Note = fmt.Sprintf("The log is too large to look through whole: only its last %d lines were looked at", r.seen)
	case r.cut:
		out.Note = "The log is too large to look through whole, and its newest lines are missing here: ask for a later start"
	case r.err != nil:
		out.Note = "Docker stopped answering before the end of the log"
	case tail == searchTail && (r.seen >= searchTail || a.Until > 0):
		out.Note = fmt.Sprintf("Looked through the last %d lines of the log", searchTail)
		out.Truncated = out.Truncated || r.seen >= searchTail
	}
	return out, nil
}

// logRead is the newest matching lines of one read, as a ring that starts at at.
type logRead struct {
	ring         []agentproto.LookLine
	at, seen     int
	dropped, cut bool
	err          error
}

func readLog(ctx context.Context, c *dockerapi.Client, a agentproto.LookLogsArgs, since, until time.Time, tail int) *logRead {
	r, text, keys := &logRead{}, strings.ToLower(a.Text), map[string]*redact.KeyLines{}
	r.cut, r.err = c.Search(ctx, a.Container, since, until, tail, searchBytes, func(t time.Time, stream, line string) {
		r.seen++
		// Every line, also those left out: one of them can be where a key starts.
		if keys[stream] == nil {
			keys[stream] = &redact.KeyLines{}
		}
		line = keys[stream].Line(line)
		ms := t.UnixMilli()
		if ms < a.Since || a.Until > 0 && ms > a.Until {
			return
		}
		line = Message(line)
		// After hiding: a search must not tell what a hidden secret holds.
		if text != "" && !strings.Contains(strings.ToLower(line), text) {
			return
		}
		l := agentproto.LookLine{T: ms, Stream: stream, Line: line}
		if len(r.ring) < a.Lines {
			r.ring = append(r.ring, l)
			return
		}
		r.ring[r.at], r.at, r.dropped = l, (r.at+1)%a.Lines, true
	})
	return r
}

// Message hides the secrets of a log message and shortens it. It shortens
// first, at a space so that no secret is left in half: hiding costs by length.
func Message(s string) string {
	const most = 4 * agentproto.MaxLookMessage
	cut := len(s) > most
	if cut {
		s = strings.ToValidUTF8(s[:most], "")
		if i := strings.LastIndexAny(s, " \t\n"); i > 0 {
			s = s[:i]
		} else {
			s = Cut(s, agentproto.MaxLookMessage)
		}
	}
	s = redact.Text(s)
	if cut {
		s = strings.TrimSuffix(s, "…") + "…"
	}
	return Cut(s, agentproto.MaxLookMessage)
}

// Cut shortens s to at most n bytes without breaking a character.
func Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

type lookInspect struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	Image        string `json:"Image"`
	RestartCount int    `json:"RestartCount"`
	State        struct {
		Status, Error, StartedAt, FinishedAt string
		ExitCode                             int
		OOMKilled                            bool
		Health                               *struct {
			Status        string
			FailingStreak int
			Log           []struct {
				Start    string
				ExitCode int
				Output   string
			}
		}
	}
	HostConfig struct {
		NetworkMode                string
		Privileged, ReadonlyRootfs bool
		Memory                     int64
		RestartPolicy              struct {
			Name              string
			MaximumRetryCount int
		}
	}
	Config struct {
		Image, User, WorkingDir string
		Env, Entrypoint, Cmd    []string
		Labels                  map[string]string
		Healthcheck             *struct{ Test []string }
	}
	Mounts []struct {
		Type, Name, Source, Destination string
		RW                              bool
	}
}

func inspect(ctx context.Context, c *dockerapi.Client, ref string) (*lookInspect, error) {
	var in lookInspect
	if err := c.Get(ctx, "/containers/"+url.PathEscape(ref)+"/json", &in); err != nil {
		return nil, err
	}
	return &in, nil
}

// Detail reads a container's configuration, last health checks and events.
func Detail(ctx context.Context, c *dockerapi.Client, ref string) (*agentproto.LookContainer, error) {
	in, err := inspect(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	out := &agentproto.LookContainer{ID: short(in.ID), Name: strings.TrimPrefix(in.Name, "/"), Image: in.Config.Image, State: in.State.Status,
		ExitCode: in.State.ExitCode, OOMKilled: in.State.OOMKilled, Error: redact.Text(in.State.Error), StartedAt: realTime(in.State.StartedAt), FinishedAt: realTime(in.State.FinishedAt),
		RestartCount: in.RestartCount, Restart: in.HostConfig.RestartPolicy.Name, User: in.Config.User, WorkingDir: in.Config.WorkingDir,
		Privileged: in.HostConfig.Privileged, ReadOnly: in.HostConfig.ReadonlyRootfs, MemoryLimit: in.HostConfig.Memory, NetworkMode: in.HostConfig.NetworkMode,
		EnvNames: []string{}, EnvHints: EnvHints(in.Config.Env), Mounts: []agentproto.LookMount{}, Events: []agentproto.LookEvent{}}
	out.Command = redact.Command(append(in.Config.Entrypoint, in.Config.Cmd...))
	if out.Restart == "" {
		out.Restart = "no"
	}
	if n := in.HostConfig.RestartPolicy.MaximumRetryCount; n > 0 {
		out.Restart += fmt.Sprintf(":%d", n)
	}
	if out.EnvHints == nil {
		out.EnvHints = []agentproto.EnvHint{}
	}
	for _, kv := range in.Config.Env {
		k, _, _ := strings.Cut(kv, "=")
		out.EnvNames = append(out.EnvNames, k)
	}
	sort.Strings(out.EnvNames)
	for _, m := range in.Mounts {
		out.Mounts = append(out.Mounts, agentproto.LookMount{Type: m.Type, Name: m.Name, HostPath: m.Source, Target: m.Destination, RW: m.RW})
	}
	sort.Slice(out.Mounts, func(i, j int) bool { return out.Mounts[i].Target < out.Mounts[j].Target })
	if h := in.State.Health; h != nil {
		out.Health = &agentproto.LookHealth{Status: h.Status, Failing: h.FailingStreak, Checks: []agentproto.LookHealthCheck{}}
		if hc := in.Config.Healthcheck; hc != nil {
			out.Health.Test = redact.Command(hc.Test)
		}
		for _, l := range h.Log {
			out.Health.Checks = append(out.Health.Checks, agentproto.LookHealthCheck{At: l.Start, ExitCode: l.ExitCode, Output: Message(strings.TrimSpace(l.Output))})
		}
	}
	now := time.Now()
	ectx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	err = c.Events(ectx, in.ID, now.Add(-24*time.Hour), now, func(e dockerapi.Event) {
		out.Events = append(out.Events, agentproto.LookEvent{At: e.Time * 1000, Action: e.Action, ExitCode: e.Actor.Attributes["exitCode"]})
		if len(out.Events) > maxLookEvents {
			out.Events = out.Events[1:]
		}
	})
	if err == nil {
		// The first one is enough: ending the read there is no error.
		first, stop := context.WithCancel(ectx)
		defer stop()
		c.Events(first, "", time.Unix(1, 0), now, func(e dockerapi.Event) {
			if out.EventsSince == 0 {
				out.EventsSince = e.Time * 1000
			}
			stop()
		})
	}
	var refused *dockerapi.StatusError
	switch {
	case errors.As(err, &refused) && refused.Code != http.StatusForbidden:
		out.Note = fmt.Sprintf("Could not read Docker's events: it answered %d", refused.Code)
	case refused != nil:
		out.Note = "The Docker socket proxy does not let Farranest read events: it needs EVENTS=1"
	case err != nil:
		out.Note = "Could not read Docker's events"
	}
	return out, nil
}

// realTime drops Docker's «never», the year 1.
func realTime(s string) string {
	if strings.HasPrefix(s, "0001-") {
		return ""
	}
	return s
}

// App is what a container says about the files of its app: its compose
// project's folder and files (and .env files), and what it mounts from the machine.
type App struct {
	Dir     string
	Compose []string
	Mounts  []string
	Labels  map[string]string
	// Image is as its configuration names it; ImageID, the one it runs.
	Image, ImageID string
}

// Declared asks Docker for it.
func Declared(ctx context.Context, c *dockerapi.Client, ref string) (*App, error) {
	in, err := inspect(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	return in.app(), nil
}

// ParseApp reads it from what «docker container inspect» prints.
func ParseApp(b []byte) (*App, error) {
	var in []lookInspect
	if err := json.Unmarshal(b, &in); err != nil || len(in) != 1 {
		return nil, errors.New("docker did not describe the container")
	}
	return in[0].app(), nil
}

func (in *lookInspect) app() *App {
	const label = "com.docker.compose.project."
	a := &App{Dir: in.Config.Labels[label+"working_dir"], Labels: in.Config.Labels, Image: in.Config.Image, ImageID: in.Image}
	for _, l := range []string{"config_files", "environment_file"} {
		for _, p := range strings.Split(in.Config.Labels[label+l], ",") {
			if p = strings.TrimSpace(p); p == "" {
				continue
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(a.Dir, p)
			}
			a.Compose = append(a.Compose, filepath.Clean(p))
		}
	}
	if filepath.IsAbs(a.Dir) && len(a.Compose) > 0 {
		a.Compose = append(a.Compose, filepath.Join(a.Dir, ".env"))
	}
	for _, m := range in.Mounts {
		if (m.Type == "bind" || m.Type == "volume") && filepath.IsAbs(m.Source) {
			a.Mounts = append(a.Mounts, filepath.Clean(m.Source))
		}
	}
	return a
}
