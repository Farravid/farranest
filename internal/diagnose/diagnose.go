// Package diagnose gathers, in one call and without a model, what a person
// would look at first when something fails: its state, the log of the moment it
// broke, what changed just before, what it depends on and what was tried.
//
// It reads everything through the API as whoever asks, so it never shows more
// than they could read, and with the secrets already hidden.
package diagnose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/caller"
)

const (
	readTimeout = 10 * time.Second
	allTimeout  = 25 * time.Second
	// Reads at once, for every diagnosis in progress, and of them inside one
	// machine: a machine that hangs must not hold up the others.
	allReads     = 12
	machineReads = 2
	// Diagnoses at once of one caller, so that none takes everyone's turns.
	callerRuns = 2
)

// Subject is what to diagnose: a monitor, container, machine or incident.
type Subject struct {
	Kind string
	ID   string
}

type Collector struct {
	doer caller.Doer
	now  func() time.Time
	// read and all are the limits of one read and of a whole diagnosis.
	read, all time.Duration
	slots     chan struct{}

	mu       sync.Mutex
	machines map[int64]chan struct{}
	callers  map[string]chan struct{}
}

func New(d caller.Doer, now func() time.Time) *Collector {
	return &Collector{doer: d, now: now, read: readTimeout, all: allTimeout, slots: make(chan struct{}, allReads), machines: map[int64]chan struct{}{}, callers: map[string]chan struct{}{}}
}

// Error is why the subject itself could not be read, as the API said it.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func notFound(what string) error {
	return &Error{Status: http.StatusNotFound, Code: "not_found", Message: what + " does not exist"}
}

// turns are those of one machine or caller.
func turns[K comparable](c *Collector, all map[K]chan struct{}, of K, most int) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if all[of] == nil {
		all[of] = make(chan struct{}, most)
	}
	return all[of]
}

// Diagnose never fails because of a part it could not read: the report says so.
func (c *Collector) Diagnose(ctx context.Context, who caller.Caller, s Subject) (*Report, error) {
	ctx, cancel := context.WithTimeout(ctx, c.all)
	defer cancel()
	turn := turns(c, c.callers, fmt.Sprintf("%+v", who), callerRuns)
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	case <-ctx.Done():
		return nil, &Error{Status: http.StatusTooManyRequests, Code: "busy", Message: "Too many diagnoses at once: wait for the others to end"}
	}
	r := &run{c: c, ctx: ctx, who: who, now: c.now(), unread: map[string][]string{}}
	if err := r.collect(s); err != nil {
		return nil, err
	}
	return r.report(), nil
}

// run is one diagnosis.
type run struct {
	c   *Collector
	ctx context.Context
	who caller.Caller
	now time.Time
	subject

	mu     sync.Mutex
	items  []item
	unread map[string][]string // reason → what was not read
}

var (
	errTimeout = errors.New("it did not answer in time")
	errTurn    = errors.New("there was no turn to read it: other reads took all the time")
	errLate    = errors.New("the time for the whole diagnosis ended before it answered")
)

// fetch reads one route. machine is the one read inside, or 0 when Farranest
// answers by itself.
func (r *run) fetch(machine int64, path string, out any) error {
	needs := []chan struct{}{r.c.slots}
	if machine != 0 {
		needs = []chan struct{}{turns(r.c, r.c.machines, machine, machineReads), r.c.slots}
	}
	for i, t := range needs {
		select {
		case t <- struct{}{}:
		case <-r.ctx.Done():
			for _, held := range needs[:i] {
				<-held
			}
			return errTurn
		}
	}
	giveBack := func() {
		for _, t := range needs {
			<-t
		}
	}
	if r.ctx.Err() != nil {
		giveBack()
		return errTurn
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.c.read)
	defer cancel()
	late := func() error {
		if r.ctx.Err() != nil {
			return errLate
		}
		return errTimeout
	}
	type answer struct {
		status int
		body   json.RawMessage
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		// The turns are given back when the read is really over, even if
		// nobody waits for it any more.
		defer giveBack()
		st, body, err := r.c.doer.Do(ctx, r.who, "GET", "/api/v1"+path, nil, nil)
		done <- answer{st, body, err}
	}()
	var a answer
	select {
	case a = <-done:
	case <-ctx.Done():
		return late()
	}
	switch {
	case ctx.Err() != nil:
		return late()
	case a.err != nil:
		return a.err
	case a.status != http.StatusOK:
		e := &Error{Status: a.status}
		var body struct{ Error, Message string }
		json.Unmarshal(a.body, &body)
		e.Code, e.Message = body.Error, body.Message
		if e.Message == "" {
			e.Message = fmt.Sprintf("error %d %s", a.status, body.Error)
		}
		return e
	}
	return json.Unmarshal(a.body, out)
}

// get reads one part of the report and, if it can't, says which and why.
func (r *run) get(machine int64, what, path string, out any) bool {
	err := r.fetch(machine, path, out)
	if err == nil {
		return true
	}
	r.miss(what, err)
	return false
}

// getAny is get for what not every installation or subject has: that it
// isn't there is not worth a line.
func (r *run) getAny(what, path string, out any) bool {
	err := r.fetch(0, path, out)
	var e *Error
	if err != nil && !(errors.As(err, &e) && e.Status == http.StatusNotFound) {
		r.miss(what, err)
	}
	return err == nil
}

func (r *run) miss(what string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.unread[err.Error()], what) {
		r.unread[err.Error()] = append(r.unread[err.Error()], what)
	}
}

func (r *run) add(it item) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, it)
}

func together(fs ...func()) {
	var wg sync.WaitGroup
	for _, f := range fs {
		wg.Go(f)
	}
	wg.Wait()
}

// ParseSubject reads the parameters of the route: exactly one must be there.
func ParseSubject(get func(string) string) (Subject, error) {
	var s Subject
	for _, k := range []string{"monitor", "container", "machine", "incident"} {
		v := strings.TrimSpace(get(k))
		if v == "" {
			continue
		}
		if s.Kind != "" {
			return s, errors.New("Give only one: monitor, container, machine or incident")
		}
		s = Subject{Kind: k, ID: v}
		if n, err := strconv.ParseInt(v, 10, 64); k != "container" && (err != nil || n <= 0) {
			return s, fmt.Errorf("%s must be the number of one", k)
		}
	}
	if s.Kind == "" {
		return s, errors.New("Say what to diagnose: monitor, container, machine or incident")
	}
	return s, nil
}
