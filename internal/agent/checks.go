package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/netcheck"
)

// Limits of checks.run. The hub decides what to check and how often; these
// bound what a hub in the wrong hands gets from this machine.
const (
	maxChecks      = 8  // at once
	maxChecksQueue = 64 // waiting for one of those
	checkWait      = 5 * time.Second
	maxCheckArgs   = 512 << 10
	maxCheckTarget = 2048
	maxCheckText   = 300 // characters of the message
	// Of the answer's headers: Go would take 10 MiB, and 8 checks run at once.
	maxCheckHeaders = 256 << 10
)

// checkSlots counts the checks running and waiting. Its zero value works.
type checkSlots struct {
	running, waiting atomic.Int32
}

var errChecksBusy = errors.New("busy: too many checks at once")

func (s *checkSlots) take(ctx context.Context) error {
	if s.waiting.Add(1) > maxChecksQueue {
		s.waiting.Add(-1)
		return errChecksBusy
	}
	defer s.waiting.Add(-1)
	for deadline := time.Now().Add(checkWait); ; {
		if s.running.Add(1) <= maxChecks {
			return nil
		}
		s.running.Add(-1)
		if time.Now().After(deadline) {
			return errChecksBusy
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *checkSlots) release() { s.running.Add(-1) }

// check makes one monitor check for the hub. Nothing about it is logged or
// kept: its arguments may carry a password.
func (a *Agent) check(ctx context.Context, data json.RawMessage) (*netcheck.Result, error) {
	if !a.Cfg.Checks.Enabled {
		return nil, errors.New("this machine does not allow checks (checks.enabled is false in agent.yml)")
	}
	if len(data) > maxCheckArgs {
		return nil, errors.New("the check is too large")
	}
	var args agentproto.CheckArgs
	if err := json.Unmarshal(data, &args); err != nil {
		return nil, errors.New("invalid check")
	}
	if err := validCheck(args.Spec); err != nil {
		return nil, err
	}
	if err := a.checks.take(ctx); err != nil {
		return nil, err
	}
	defer a.checks.release()
	c := netcheck.New()
	c.Transport.MaxResponseHeaderBytes = maxCheckHeaders
	c.Forbidden = func() []string {
		return append([]string{a.Cfg.Docker.Endpoint, a.Cfg.Docker.Actions}, args.Forbidden...)
	}
	c.Reveal = func(_, plain string) string { return plain }
	r := c.Run(ctx, args.Spec)
	if t := []rune(r.Message); len(t) > maxCheckText {
		r.Message = string(t[:maxCheckText]) + "…"
	}
	return &r, nil
}

func validCheck(s netcheck.Spec) error {
	switch s.Type {
	case "http":
		if u, err := url.Parse(s.Target); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("invalid check: the address must start with http:// or https://")
		}
	case "tcp", "ping", "dns":
	default:
		return errors.New("invalid check: this agent checks http, tcp, ping and dns")
	}
	switch {
	case s.Target == "" || len(s.Target) > maxCheckTarget:
		return errors.New("invalid check: target")
	case s.Timeout < 1 || s.Timeout > netcheck.MaxTimeout:
		return errors.New("invalid check: timeout")
	case len(s.Headers) > netcheck.MaxHeaders || len(s.Body) > netcheck.MaxBody:
		return errors.New("invalid check: the request is too large")
	}
	return nil
}
