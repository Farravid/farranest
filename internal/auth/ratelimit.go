package auth

import (
	"sync"
	"time"
)

// Limiter throttles failed logins per key (user name or IP): after Max
// failures inside Window the key is locked, doubling the lock each time.
type Limiter struct {
	Max    int
	Window time.Duration
	Now    func() time.Time
	mu     sync.Mutex
	m      map[string]*limitRec
	known  map[string]time.Time // "user|ip" of good logins, see Remember
}

type limitRec struct {
	fails   []time.Time
	until   time.Time
	strikes int
}

func NewLimiter() *Limiter {
	return &Limiter{Max: 5, Window: 15 * time.Minute, Now: time.Now, m: map[string]*limitRec{}}
}

func (l *Limiter) Check(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[key]
	if r == nil {
		return true, 0
	}
	if now := l.Now(); now.Before(r.until) {
		return false, r.until.Sub(now)
	}
	return true, 0
}

func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	r := l.m[key]
	if r == nil {
		r = &limitRec{}
		l.m[key] = r
	}
	keep := r.fails[:0]
	for _, t := range r.fails {
		if now.Sub(t) < l.Window {
			keep = append(keep, t)
		}
	}
	r.fails = append(keep, now)
	if len(r.fails) >= l.Max {
		r.strikes++
		lock := time.Minute << (r.strikes - 1)
		if lock > time.Hour || lock <= 0 {
			lock = time.Hour
		}
		r.until = now.Add(lock)
		r.fails = nil
	}
	if len(l.m) > 10000 { // bound memory under a spray of random user names
		for k, v := range l.m {
			// Fails are only trimmed on that key's next Fail: one that never
			// comes back keeps its old fails, so they count as stale here.
			stale := len(v.fails) == 0 || now.Sub(v.fails[len(v.fails)-1]) >= l.Window
			if now.After(v.until) && stale {
				delete(l.m, k)
			}
		}
	}
}

func (l *Limiter) Success(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

// knownTTL is how long a good login keeps its IP known to the limiter.
const knownTTL = 30 * 24 * time.Hour

// Remember records a good login ("user|ip"), so that IP is spared the
// per-user lock (see Manager.Authenticate). Bounded like the failures.
func (l *Limiter) Remember(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	if l.known == nil {
		l.known = map[string]time.Time{}
	}
	l.known[key] = now
	if len(l.known) > 10000 {
		for k, t := range l.known {
			if now.Sub(t) > knownTTL {
				delete(l.known, k)
			}
		}
		if len(l.known) > 10000 {
			clear(l.known)
			l.known[key] = now
		}
	}
}

func (l *Limiter) Remembered(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.known[key]
	return ok && l.Now().Sub(t) <= knownTTL
}
