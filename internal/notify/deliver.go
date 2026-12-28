package notify

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
)

const (
	maxAge  = 24 * time.Hour  // a notice older than this is given up; lateNote relies on it being a day at most
	maxLane = 200             // notices waiting for one channel
	lateFor = 2 * time.Minute // from then on a notice says when it happened and respects quiet hours

	noticeField = "notify.delivery" // secrets field of a stored notice
)

// The waits after each failure; the last one repeats. When the channel surely
// did not get the notice, asking often costs nothing. When it may have (it
// answered an error, or not in time), every retry can be a duplicate.
var (
	waitUnreached = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute}
	waitUnsure    = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour, 4 * time.Hour}
)

func waitAfter(waits []time.Duration, failures int) time.Duration {
	return waits[min(failures, len(waits))-1]
}

// job is one notice on its way to one channel.
type job struct {
	id      int64 // its row in notice_deliveries; 0 when it could not be stored
	channel string
	n       Notification
	at      time.Time // when it was queued
	fails   int
	next    time.Time // not before this
}

// savedNotice is a Notification with the fields its own JSON, made for the
// webhook and the API, leaves out.
type savedNotice struct {
	Notification
	Event         string
	AlertIDs      []int64
	Actions       []Action
	Priority      int
	Webhook       *WebhookEvent
	Monitor       string
	Status        string
	RouteSeverity Severity
	PeopleOnly    bool
}

func encodeNotice(box *secrets.Box, n Notification) (string, error) {
	b, err := json.Marshal(savedNotice{n, n.Event, n.AlertIDs, n.Actions, n.Priority, n.Webhook, n.Monitor, n.Status, n.RouteSeverity, n.peopleOnly})
	if err != nil {
		return "", err
	}
	return box.Seal(noticeField, string(b))
}

func decodeNotice(box *secrets.Box, sealed string) (Notification, error) {
	plain, err := box.Open(noticeField, sealed)
	if err != nil {
		return Notification{}, err
	}
	var s savedNotice
	if err := json.Unmarshal([]byte(plain), &s); err != nil {
		return Notification{}, err
	}
	n := s.Notification
	n.Event, n.AlertIDs, n.Actions, n.Priority, n.Webhook = s.Event, s.AlertIDs, s.Actions, s.Priority, s.Webhook
	n.Monitor, n.Status, n.RouteSeverity, n.peopleOnly = s.Monitor, s.Status, s.RouteSeverity, s.PeopleOnly
	return n, nil
}

// Reseal seals the stored notices again with the current key. One that does
// not open is left for Run, which discards it.
func Reseal(ctx context.Context, db *sql.DB, box *secrets.Box) error {
	rows, err := db.QueryContext(ctx, `SELECT id, notice FROM notice_deliveries`)
	if err != nil {
		return err
	}
	defer rows.Close()
	changed := map[int64]string{}
	for rows.Next() {
		var id int64
		var v string
		if err := rows.Scan(&id, &v); err != nil {
			return err
		}
		if out, ch, err := box.Reseal(noticeField, v); err == nil && ch {
			changed[id] = out
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, v := range changed {
		if _, err := db.ExecContext(ctx, `UPDATE notice_deliveries SET notice=? WHERE id=?`, v, id); err != nil {
			return err
		}
	}
	return nil
}

// keep stores jobs and, when it changed, what quiet hours hold, all or
// nothing: the summary is never out of one without being in the other. It
// outlives ctx, so a notice taken as the hub stops is not lost. When it fails
// (a full disk) the jobs still go out from memory.
func (d *Dispatcher) keep(ctx context.Context, jobs []*job, heldChanged bool) {
	if d.Store == nil || len(jobs) == 0 && !heldChanged {
		return
	}
	ctx = context.WithoutCancel(ctx)
	ids := make([]int64, len(jobs))
	err := func() error {
		tx, err := d.Store.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if heldChanged {
			if err := store.PutJSONTx(ctx, tx, heldKey, d.held); err != nil {
				return err
			}
		}
		for i, j := range jobs {
			sealed, err := encodeNotice(d.Settings.Box, j.n)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO notice_deliveries(channel,notice,queued_at) VALUES(?,?,?)`, j.channel, sealed, j.at.UnixMilli())
			if err != nil {
				return err
			}
			if ids[i], err = res.LastInsertId(); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		d.Log.Warn("could not store the pending notices: a restart would lose them", "err", err)
		return
	}
	for i, j := range jobs {
		j.id = ids[i]
	}
}

// restore reads the deliveries the last run left pending, oldest first.
func (d *Dispatcher) restore(ctx context.Context) []*job {
	if d.Store == nil {
		return nil
	}
	rows, err := d.Store.DB.QueryContext(ctx, `SELECT id,channel,notice,queued_at FROM notice_deliveries ORDER BY id`)
	if err != nil {
		d.Log.Warn("could not read the pending notices", "err", err)
		return nil
	}
	defer rows.Close()
	var jobs, unreadable []*job
	for rows.Next() {
		var sealed string
		var at int64
		j := &job{}
		if err := rows.Scan(&j.id, &j.channel, &sealed, &at); err != nil {
			d.Log.Warn("could not read a pending notice", "err", err)
			continue
		}
		j.at = time.UnixMilli(at)
		if j.n, err = decodeNotice(d.Settings.Box, sealed); err != nil {
			unreadable = append(unreadable, j)
			continue
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	for _, j := range unreadable {
		d.discard(ctx, j, "it does not open with FARRANEST_SECRET_KEY")
	}
	return jobs
}

func (d *Dispatcher) forget(ctx context.Context, j *job) {
	if j.id == 0 {
		return
	}
	if _, err := d.Store.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM notice_deliveries WHERE id=?`, j.id); err != nil {
		d.Log.Warn("could not clear a finished notice: a restart may send it again", "channel", j.channel, "title", j.n.Title, "err", err)
	}
}

func (d *Dispatcher) discard(ctx context.Context, j *job, why string) {
	d.Log.Warn("notification discarded", "channel", j.channel, "title", j.n.Title, "at", j.n.At, "reason", why)
	d.forget(ctx, j)
}

// lane is what waits for one channel, oldest first. Each has its own worker,
// so a channel that is down does not hold back the others.
type lane struct {
	channel string
	wake    chan struct{}
	mu      sync.Mutex
	jobs    []*job

	// Only the worker uses these.
	fails int       // tries in a row that did not reach the channel
	next  time.Time // when to try to reach it again
}

// add queues j and returns the notice that had to leave to make room: the
// oldest of the least severe.
func (l *lane) add(j *job) (out *job) {
	l.mu.Lock()
	l.jobs = append(l.jobs, j)
	if len(l.jobs) > maxLane {
		out = slices.MinFunc(l.jobs, func(a, b *job) int { return cmp.Compare(Rank(a.n.Effective()), Rank(b.n.Effective())) })
		l.removeLocked(out)
	}
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return out
}

func (l *lane) removeLocked(j *job) {
	l.jobs = slices.DeleteFunc(l.jobs, func(o *job) bool { return o == j })
}

func (l *lane) remove(j *job) { l.mu.Lock(); l.removeLocked(j); l.mu.Unlock() }

func (l *lane) has(j *job) bool { l.mu.Lock(); defer l.mu.Unlock(); return slices.Contains(l.jobs, j) }

func (l *lane) pending() []*job { l.mu.Lock(); defer l.mu.Unlock(); return slices.Clone(l.jobs) }

// enqueue hands jobs to the workers of their channels.
func (d *Dispatcher) enqueue(ctx context.Context, jobs []*job) {
	for _, j := range jobs {
		l := d.lanes[j.channel]
		if l == nil {
			l = &lane{channel: j.channel, wake: make(chan struct{}, 1)}
			d.lanes[j.channel] = l
			d.workers.Go(func() { d.work(ctx, l) })
		}
		if out := l.add(j); out != nil {
			d.discard(ctx, out, "too many notices waiting for this channel")
		}
	}
}

func (d *Dispatcher) work(ctx context.Context, l *lane) {
	for {
		var again <-chan time.Time
		if wait, pending := d.round(ctx, l); pending {
			again = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		case <-again:
		}
	}
}

// round tries, in order, every notice of l that is due. It says how long to
// wait for the next round when some are left. A new notice starts a round at
// once, also on a channel that was not answering: it may be back.
func (d *Dispatcher) round(ctx context.Context, l *lane) (wait time.Duration, pending bool) {
	later := func(t time.Duration) {
		if !pending || t < wait {
			wait, pending = max(t, 0), true
		}
	}
	for _, j := range l.pending() {
		if ctx.Err() != nil {
			return 0, false
		}
		if !l.has(j) { // left to make room
			continue
		}
		now := d.now()
		ch, ok := d.channel(l.channel)
		switch {
		case !ok:
			l.remove(j)
			d.discard(ctx, j, "its channel was removed or turned off")
			continue
		case now.Sub(j.at) > maxAge:
			l.remove(j)
			d.discard(ctx, j, "it could not be delivered in a day")
			continue
		case now.Sub(j.at) > lateFor && forPeople(ch) && j.n.Effective() != SeverityCritical && d.quiet(now):
			// Quiet hours began while it waited.
			later(d.tick)
			continue
		case j.next.After(now):
			later(j.next.Sub(now))
			continue
		}
		reached, err := d.try(ctx, ch, j.n)
		if err != nil && ctx.Err() != nil {
			return 0, false // stopping: the next run tries it again
		}
		if err == nil {
			l.fails = 0
			l.remove(j)
			d.forget(ctx, j)
			continue
		}
		if !reached {
			l.fails++
			if l.fails == len(waitUnreached) {
				d.Log.Warn("notification channel does not answer, will keep trying", "channel", l.channel, "waiting", len(l.pending()), "err", err)
			}
			later(waitAfter(waitUnreached, l.fails))
			return wait, pending // the rest would fail too, and keep their order
		}
		// The channel answers, so the others go on: it may be this notice.
		l.fails = 0
		j.fails++
		j.next = d.now().Add(waitAfter(waitUnsure, j.fails))
		if end := j.at.Add(maxAge + time.Second); end.Before(j.next) {
			j.next = end // to discard it on time
		}
		if j.fails == 4 {
			d.Log.Warn("notification failed, will keep trying", "channel", l.channel, "title", j.n.Title, "err", err)
		}
		later(j.next.Sub(d.now()))
	}
	return wait, pending
}

// channel is the channel called name as it is set now, if it is on.
func (d *Dispatcher) channel(name string) (routed, bool) {
	for _, ch := range d.channels("") {
		if ch.Name() == name {
			return ch, true
		}
	}
	return routed{}, false
}

// try sends n once. reached is false when the channel surely did not take it.
func (d *Dispatcher) try(ctx context.Context, ch routed, n Notification) (reached bool, err error) {
	at := n.At
	n = d.prepare(ch, n)
	if forPeople(ch) && d.now().Sub(at) > lateFor {
		n.Message += "\n" + d.lateNote(at)
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var asked, wrote atomic.Bool
	c = httptrace.WithClientTrace(c, &httptrace.ClientTrace{
		GetConn:      func(string) { asked.Store(true) },
		WroteHeaders: func() { wrote.Store(true) },
	})
	err = ch.Send(c, n)
	if err == nil || errors.Is(err, outbound.ErrAirgap) {
		return true, nil
	}
	switch {
	case wrote.Load():
		// Even if what failed is a connection: an earlier request of the same
		// notice (another chat of the channel) got through.
		return !turnedAway(err), err
	case asked.Load():
		return false, err
	}
	return !unreached(err), err // not HTTP: email, MQTT
}

// lateNote says when a notice that arrives late happened. It has none of the
// characters Telegram's MarkdownV2 reserves: a template may be written in it.
func (d *Dispatcher) lateNote(at time.Time) string {
	s := d.Settings.Get().General
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		loc = time.UTC
	}
	at = at.In(loc)
	text := "Delayed notice, from yesterday at "
	if d.now().In(loc).YearDay() == at.YearDay() {
		text = "Delayed notice, from "
	}
	return l10n.Translate(s.Lang(), text+at.Format("15:04"))
}

// errUnreached marks an error from before the channel got anything.
var errUnreached = errors.New("not reached")

// unreached: the connection was never made.
func unreached(err error) bool {
	var op *net.OpError
	var dns *net.DNSError
	return errors.Is(err, errUnreached) || errors.As(err, &op) && op.Op == "dial" || errors.As(err, &dns)
}

// turnedAway: the answer means the request was refused before anyone handled
// it: a wrong token or address, too many requests, or a proxy whose service is
// down. A proxy's timeout (504) does not: the service may have taken it.
func turnedAway(err error) bool {
	var st *statusError
	if !errors.As(err, &st) {
		return false
	}
	switch st.code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests,
		http.StatusBadGateway, http.StatusServiceUnavailable,
		521, 522, 523, 530: // Cloudflare: the origin is down or unreachable
		return true
	}
	return false
}
