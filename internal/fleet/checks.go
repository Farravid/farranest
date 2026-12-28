package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/netcheck"
	"github.com/farravid/farranest/internal/uptime"
)

// Monitors checked from a machine: its agent makes the check and the engine
// treats the answer like one of its own. Not getting an answer says nothing
// about the target, so it is inconclusive, never a failure.

// Machine.Checks.
const (
	checksReady    = "ready"
	checksDisabled = "disabled" // checks.enabled is off in its agent.yml
	checksOld      = "old"      // its agent doesn't know how
	checksOffline  = "offline"
	// Its agent is the one for Windows, which only measures.
	checksUnsupported = "unsupported"
)

// measuresOnly: updating its agent would not give it what it lacks.
func (m *mstate) measuresOnly() bool { return m.os == "windows" }

// ability is something an agent does only if its agent.yml allows it.
type ability struct {
	on, off        string // the features that announce it
	errOff, errOld error
}

var (
	canCheck   = ability{on: agentproto.FeatureChecks, off: agentproto.FeatureChecksOff}
	canLook    = ability{agentproto.FeatureLook, agentproto.FeatureLookOff, ErrLookOff, ErrLookOld}
	canEdit    = ability{agentproto.FeatureEdit, agentproto.FeatureEditOff, ErrEditOff, ErrEditOld}
	canCommand = ability{agentproto.FeatureCommands, agentproto.FeatureCommandsOff, ErrCommandsOff, ErrCommandsOld}
)

func (m *mstate) can(a ability) string {
	switch {
	case m.measuresOnly():
		return checksUnsupported
	case slices.Contains(m.features, a.off):
		return checksDisabled
	case m.peer == nil && (len(m.features) == 0 || slices.Contains(m.features, a.on)):
		return checksOffline // without features nobody has said yet
	case !slices.Contains(m.features, a.on):
		return checksOld
	}
	return checksReady
}

// ableLocked is the approved machine, connected, or why it can't do a now.
func (f *Fleet) ableLocked(id int64, a ability) (*mstate, error) {
	m := f.ms[id]
	if m == nil || m.approval != "approved" {
		return nil, ErrNotFound
	}
	switch m.can(a) {
	case checksUnsupported:
		return nil, ErrMeasureOnly
	case checksDisabled:
		return nil, a.errOff
	case checksOld:
		return nil, a.errOld
	}
	if m.peer == nil {
		return nil, ErrNotConnected
	}
	return m, nil
}

// CanCheckFrom: only an approved machine, whatever its state right now.
func (f *Fleet) CanCheckFrom(id int64) bool {
	_, ok := f.approvedMachine(id)
	return ok
}

func (f *Fleet) pauseCheckedFrom(ctx context.Context, id int64, name string) {
	paused, err := f.Engine.PauseCheckedFrom(ctx, id, fmt.Sprintf("Paused: %s, the machine it was checked from, is no longer in Farranest", name))
	if err != nil {
		f.Log.Warn("could not pause the monitors of a machine that left", "machine", id, "err", err)
	} else if len(paused) > 0 {
		f.Audit.Record(ctx, "system", "monitor.pause", fmt.Sprintf("machine:%d", id), fmt.Sprintf("Paused because %s left Farranest: %s", name, strings.Join(paused, ", ")), nil)
	}
}

// checkMargin is what the agent gets on top of the check's own timeout: its
// queue and the way there and back.
const checkMargin = 10 * time.Second

// maxCheckAnswer is far above a verdict with the longest message an agent sends.
const maxCheckAnswer = 16 << 10

func (f *Fleet) probeFrom(ctx context.Context, cfg uptime.Config, base uptime.Prober) uptime.Observation {
	unknown := func(format string, a ...any) uptime.Observation {
		return uptime.Observation{At: f.clock(), Outcome: uptime.OutcomeInconclusive, Message: fmt.Sprintf(format, a...)}
	}
	f.mu.Lock()
	loaded := f.ms != nil
	m := f.ms[cfg.CheckFrom]
	var name, state string
	var p Peer
	if m != nil && m.approval == "approved" {
		name, state, p = m.name, m.can(canCheck), m.peer
	}
	f.mu.Unlock()
	switch {
	case !loaded:
		return unknown("Farranest is starting")
	case name == "":
		return unknown("The machine it is checked from is no longer in Farranest")
	case state == checksUnsupported:
		return unknown("%s runs Windows, where the agent only measures: pick another machine to check from", name)
	case p == nil:
		return unknown("%s, the machine it is checked from, is not connected", name)
	case state == checksDisabled:
		return unknown("%s does not allow checks: set checks.enabled in its agent.yml", name)
	case state == checksOld:
		return unknown("The agent on %s is too old to make checks: update it", name)
	}
	if f.Demo {
		return base(ctx, cfg)
	}
	args, err := f.checkArgs(ctx, cfg)
	if err != nil {
		return unknown("%s", err)
	}
	limit := time.Duration(cfg.Timeout)*time.Second + checkMargin
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	data, err := p.Call(ctx, "checks.run", args)
	var refused *RemoteError
	switch {
	case errors.As(err, &refused):
		return unknown("%s did not make the check: %s", name, checkText(refused.Msg))
	case errors.Is(err, context.DeadlineExceeded):
		return unknown("%s did not answer in time", name)
	case err != nil:
		return unknown("%s, the machine it is checked from, is not connected", name)
	}
	var r netcheck.Result
	if len(data) > maxCheckAnswer || json.Unmarshal(data, &r) != nil {
		return unknown("%s sent an answer Farranest does not understand", name)
	}
	switch r.Outcome {
	case netcheck.OK, netcheck.Degraded, netcheck.Fail, netcheck.Inconclusive:
	default:
		return unknown("%s sent an answer Farranest does not understand", name)
	}
	// JSON has no NaN or infinity. More than the wait for the answer is a lie.
	if r.LatencyMs != nil && (*r.LatencyMs < 0 || *r.LatencyMs > float64(limit.Milliseconds())) {
		r.LatencyMs = nil
	}
	// NetError stays out: it makes the engine doubt the hub's own network.
	return uptime.Observation{At: f.clock(), Outcome: uptime.Outcome(r.Outcome), LatencyMs: r.LatencyMs, Message: checkText(r.Message), CertExpiresAt: r.CertExpiresAt, CertIssuedAt: r.CertIssuedAt}
}

// checkArgs opens the monitor's secrets: the agent has no key for them.
func (f *Fleet) checkArgs(ctx context.Context, cfg uptime.Config) (agentproto.CheckArgs, error) {
	a := agentproto.CheckArgs{Spec: cfg.Spec()}
	open := func(field, sealed string) (string, error) {
		if v := f.Settings.Reveal(field, sealed); v != "" {
			return v, nil
		}
		return "", netcheck.ErrCantReveal
	}
	var err error
	if a.AuthSecret != "" {
		if a.AuthSecret, err = open(netcheck.FieldAuthSecret, a.AuthSecret); err != nil {
			return a, err
		}
	}
	a.Headers = slices.Clone(a.Headers)
	for i := range a.Headers {
		if h := &a.Headers[i]; h.Secret {
			if h.Value, err = open(netcheck.FieldHeader, h.Value); err != nil {
				return a, err
			}
		}
	}
	if f.DockerAPI != nil {
		var missing []string
		a.Forbidden, missing = netcheck.ResolveEndpoints(ctx, f.DockerAPI())
		f.noteUnresolved(missing)
	}
	return a, nil
}

// noteUnresolved logs a Docker endpoint once, not at every check, until it
// resolves again.
func (f *Fleet) noteUnresolved(missing []string) {
	f.mu.Lock()
	before := f.dockerUnresolved
	f.dockerUnresolved = missing
	f.mu.Unlock()
	for _, e := range missing {
		if !slices.Contains(before, e) {
			f.Log.Warn("a Docker endpoint does not resolve: machines that make checks try its name themselves to refuse it", "endpoint", e)
		}
	}
}

// checkText is text from an agent on its way to the history and to notices.
func checkText(s string) string {
	s = s[:min(len(s), 4096)]
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if t := []rune(s); len(t) > 500 {
		s = string(t[:500]) + "…"
	}
	return s
}
