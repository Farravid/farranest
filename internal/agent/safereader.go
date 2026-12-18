package agent

import (
	"os"
	"sync"
	"time"
)

// SafeReader reads sysfs files that may hang (amdgpu reads that go through the
// SMU can block for a long time). Each file is read in its own goroutine with a
// deadline; at most one read per file is in flight, so a stuck read never
// piles up goroutines; after a failure the file backs off exponentially.
type SafeReader struct {
	Timeout    time.Duration                     // per read; default 2 s
	MinBackoff time.Duration                     // default 10 s
	MaxBackoff time.Duration                     // default 10 min
	Read       func(path string) ([]byte, error) // default os.ReadFile
	Now        func() time.Time

	mu    sync.Mutex
	files map[string]*fileState
}

type fileState struct {
	inFlight bool
	failures int
	next     time.Time
}

func (r *SafeReader) defaults() {
	if r.Timeout == 0 {
		r.Timeout = 2 * time.Second
	}
	if r.MinBackoff == 0 {
		r.MinBackoff = 10 * time.Second
	}
	if r.MaxBackoff == 0 {
		r.MaxBackoff = 10 * time.Minute
	}
	if r.Read == nil {
		r.Read = os.ReadFile
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.files == nil {
		r.files = map[string]*fileState{}
	}
}

// Get returns the file's contents, or ok=false when the read failed, timed
// out, is still stuck from a previous attempt, or the file is backing off.
func (r *SafeReader) Get(path string) ([]byte, bool) {
	r.mu.Lock()
	r.defaults()
	st := r.files[path]
	if st == nil {
		st = &fileState{}
		r.files[path] = st
	}
	now := r.Now()
	if st.inFlight || now.Before(st.next) {
		r.mu.Unlock()
		return nil, false
	}
	st.inFlight = true
	read, timeout := r.Read, r.Timeout
	r.mu.Unlock()

	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := read(path)
		// The read finished (maybe long after the deadline): allow the next
		// one before the caller hears of it, or its next Get could still see
		// it in flight and be refused without a read.
		r.mu.Lock()
		st.inFlight = false
		r.mu.Unlock()
		ch <- result{b, err}
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case res := <-ch:
		if res.err != nil {
			r.fail(st)
			return nil, false
		}
		r.mu.Lock()
		st.failures, st.next = 0, time.Time{}
		r.mu.Unlock()
		return res.b, true
	case <-t.C:
		r.fail(st)
		return nil, false
	}
}

func (r *SafeReader) fail(st *fileState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st.failures++
	d := r.MinBackoff
	for i := 1; i < st.failures && d < r.MaxBackoff; i++ {
		d *= 2
	}
	if d > r.MaxBackoff {
		d = r.MaxBackoff
	}
	st.next = r.Now().Add(d)
}

// Backoff reports when path may be read again (zero: now).
func (r *SafeReader) Backoff(path string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.files[path]; st != nil {
		return st.next
	}
	return time.Time{}
}
