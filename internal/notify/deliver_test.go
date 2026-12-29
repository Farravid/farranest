package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// house is a data directory and the network its notices leave through. The
// tests run in a synctest bubble, so hours of waiting take no time.
type house struct {
	t    *testing.T
	st   *store.Store
	box  *secrets.Box
	set  *settings.Service
	logs logBuf

	mu     sync.Mutex
	answer func(host string, m ntfyMsg) (int, error) // 0, nil: 200
	got    map[string][]ntfyMsg
	tries  map[string]int
}

func newHouse(t *testing.T) *house {
	h := &house{t: t, got: map[string][]ntfyMsg{}, tries: map[string]int{}}
	var err error
	if h.st, err = store.Open(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	h.box, _ = secrets.New(secrets.Keys{Seal: [32]byte{1}})
	if h.set, err = settings.Load(context.Background(), h.st, h.box, ""); err != nil {
		t.Fatal(err)
	}
	h.edit(func(a *settings.All) {
		a.General.Timezone = "Etc/UTC"
		a.Notifications.Ntfy = settings.Ntfy{Enabled: true, Server: "https://ntfy.example.com", Topic: "t"}
	})
	return h
}

func (h *house) edit(f func(a *settings.All)) {
	h.t.Helper()
	if _, err := h.set.Update(context.Background(), func(a *settings.All) error { f(a); return nil }); err != nil {
		h.t.Fatal(err)
	}
}

func (h *house) answers(f func(host string, m ntfyMsg) (int, error)) {
	h.mu.Lock()
	h.answer = f
	h.mu.Unlock()
}

func offline(string, ntfyMsg) (int, error) {
	return 0, &net.OpError{Op: "dial", Err: errors.New("network is unreachable")}
}

func (h *house) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	var m ntfyMsg
	json.Unmarshal(b, &m)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tries[r.URL.Host]++
	code := 0
	var err error
	if h.answer != nil {
		code, err = h.answer(r.URL.Host, m)
	}
	tr := httptrace.ContextClientTrace(r.Context())
	tr.GetConn(r.URL.Host)
	if err != nil {
		return nil, err
	}
	tr.WroteHeaders()
	if code == 0 {
		code = 200
		h.got[r.URL.Host] = append(h.got[r.URL.Host], m)
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}, Request: r}, nil
}

func (h *house) titles(host string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return titles(h.got[host])
}

func (h *house) message(host string, i int) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.got[host][i].Message
}

func (h *house) count(host string) (got, tries int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.got[host]), h.tries[host]
}

// logBuf is a log that can be read while it is written.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// start runs a dispatcher; stop is a clean shutdown.
func (h *house) start() (d *Dispatcher, stop func()) {
	out := outbound.New()
	out.Client = &http.Client{Transport: h}
	d = NewDispatcher(h.set, out, false, slog.New(slog.NewTextHandler(&h.logs, nil)))
	d.Store = h.st
	ctx, cancel := context.WithCancel(context.Background())
	go d.Run(ctx)
	return d, func() { cancel(); d.Stop(context.Background()) }
}

func (h *house) rows() (n int) {
	h.t.Helper()
	if err := h.st.DB.QueryRow(`SELECT count(*) FROM notice_deliveries`).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func bubble(t *testing.T, f func(t *testing.T, h *house)) {
	synctest.Test(t, func(t *testing.T) {
		h := newHouse(t)
		defer h.st.Close()
		f(t, h)
	})
}

const ntfyHost, hookHost = "ntfy.example.com", "hook.example.com"

func down(title string) Notification {
	return Notification{Kind: "down", Title: title, Message: "timeout", Severity: SeverityCritical}
}

// The house loses its connection for hours: what happened meanwhile arrives
// once, in order, soon after it is back, and says when it happened.
func TestNoticeSurvivesHoursOffline(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.answers(offline)
		d, stop := h.start()
		defer stop()
		at := time.Now().UTC().Format("15:04")
		d.Send(down("Down: disk"))
		time.Sleep(time.Hour)
		d.Send(down("Down: web"))
		time.Sleep(4 * time.Hour)
		if got := h.titles(ntfyHost); got != "" || h.rows() != 2 {
			t.Fatalf("offline: got %q, %d rows", got, h.rows())
		}
		h.answers(nil)
		time.Sleep(6 * time.Minute)
		if got := h.titles(ntfyHost); got != "Down: disk|Down: web" {
			t.Fatalf("got %q", got)
		}
		if m := h.message(ntfyHost, 0); m != "timeout\nDelayed notice, from "+at {
			t.Errorf("message = %q", m)
		}
		d.Send(down("Down: db"))
		time.Sleep(24 * time.Hour)
		if got := h.titles(ntfyHost); got != "Down: disk|Down: web|Down: db" || h.rows() != 0 {
			t.Errorf("later: got %q, %d rows", got, h.rows())
		}
		if m := h.message(ntfyHost, 2); m != "timeout" {
			t.Errorf("a notice on time says %q", m)
		}
	})
}

func TestNoticeSurvivesARestart(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.answers(offline)
		d, stop := h.start()
		d.Send(Notification{Kind: "approval", Title: "Approve", Severity: SeverityWarning,
			Actions: []Action{{Action: "http", Label: "Approve", URL: "https://farranest.example.com/approve?t=TOKEN"}}})
		time.Sleep(time.Minute)
		stop()
		var stored string
		h.st.DB.QueryRow(`SELECT notice FROM notice_deliveries`).Scan(&stored)
		if !strings.HasPrefix(stored, "v2:") {
			t.Errorf("the notice is stored in the clear: %q", stored)
		}
		h.answers(nil)
		for range 2 { // and only once
			_, stop = h.start()
			time.Sleep(time.Minute)
			stop()
		}
		if got := h.titles(ntfyHost); got != "Approve" || h.rows() != 0 {
			t.Errorf("got %q, %d rows left", got, h.rows())
		}
	})
}

// What was sent as the hub stopped, with Run already gone, is not lost.
func TestStopStoresWhatIsQueued(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		d, stop := h.start()
		stop()
		d.Send(down("Down: web"))
		d.Stop(context.Background())
		if h.titles(ntfyHost) != "" || h.rows() != 1 {
			t.Fatalf("got %q, %d rows", h.titles(ntfyHost), h.rows())
		}
		_, stop = h.start()
		time.Sleep(time.Second)
		stop()
		if got := h.titles(ntfyHost); got != "Down: web" {
			t.Errorf("got %q", got)
		}
	})
}

// The summary of quiet hours is a delivery like any other: the connection is
// down when they end, and the hub restarts before it is back.
func TestQuietSummarySurvivesOfflineAndRestart(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.edit(func(a *settings.All) { quietNow(a, true) }) // an hour left
		d, stop := h.start()
		d.Send(Notification{Kind: "degraded", Title: "Degraded: web", Severity: SeverityWarning})
		time.Sleep(time.Minute)
		h.answers(offline)
		time.Sleep(2 * time.Hour)
		stop()
		h.answers(nil)
		_, stop = h.start()
		time.Sleep(time.Hour)
		stop()
		if got := h.titles(ntfyHost); got != "Quiet hours are over: 1 notice" {
			t.Errorf("got %q", got)
		}
	})
}

// A warning that could not leave before quiet hours waits for their end; a
// critical one does not.
func TestLateNoticeRespectsQuietHours(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.answers(offline)
		d, stop := h.start()
		defer stop()
		d.Send(Notification{Kind: "degraded", Title: "Degraded: web", Severity: SeverityWarning})
		d.Send(down("Down: db"))
		time.Sleep(10 * time.Minute)
		h.edit(func(a *settings.All) { quietNow(a, true) })
		h.answers(nil)
		time.Sleep(30 * time.Minute)
		if got := h.titles(ntfyHost); got != "Down: db" {
			t.Fatalf("during quiet hours got %q", got)
		}
		time.Sleep(time.Hour)
		if got := h.titles(ntfyHost); got != "Down: db|Degraded: web" {
			t.Errorf("after quiet hours got %q", got)
		}
	})
}

// A notice its channel answers with an error does not hold back the next, and
// is tried a few times, not hundreds: some may have been delivered.
func TestRefusedNoticeDoesNotBlockItsChannel(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.answers(func(_ string, m ntfyMsg) (int, error) {
			if m.Title == "Bad" {
				return 500, nil
			}
			return 0, nil
		})
		d, stop := h.start()
		defer stop()
		d.Send(down("Bad"))
		d.Send(down("Down: web"))
		time.Sleep(time.Second)
		if got := h.titles(ntfyHost); got != "Down: web" {
			t.Fatalf("got %q", got)
		}
		time.Sleep(25 * time.Hour)
		if _, n := h.count(ntfyHost); n < 9 || n > 15 {
			t.Errorf("tried %d times in a day", n)
		}
		if h.rows() != 0 || !strings.Contains(h.logs.String(), "could not be delivered in a day") {
			t.Errorf("%d rows left, log:\n%s", h.rows(), h.logs.String())
		}
	})
}

// A channel down for hours keeps a limited number of notices, the severe ones
// first, and gives them up after a day. The other channel gets everything.
func TestPendingNoticesAreLimited(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.edit(func(a *settings.All) {
			a.Notifications.Webhook = settings.Webhook{Enabled: true, URL: "https://" + hookHost}
		})
		h.answers(func(host string, m ntfyMsg) (int, error) {
			if host == ntfyHost {
				return offline(host, m)
			}
			return 0, nil
		})
		d, stop := h.start()
		defer stop()
		d.Send(down("Down: first"))
		for i := range maxLane + 9 {
			d.Send(Notification{Kind: "update.succeeded", Title: fmt.Sprintf("Updated: %d", i), Severity: SeverityInfo})
			time.Sleep(time.Second)
		}
		if n, _ := h.count(hookHost); n != maxLane+10 {
			t.Errorf("the webhook got %d", n)
		}
		if n := h.rows(); n != maxLane {
			t.Fatalf("%d rows, want %d", n, maxLane)
		}
		if n := strings.Count(h.logs.String(), "too many notices"); n != 10 {
			t.Errorf("%d discards logged, want 10", n)
		}
		h.answers(nil)
		time.Sleep(6 * time.Minute)
		if got := h.titles(ntfyHost); !strings.HasPrefix(got, "Down: first|Updated: 10|") {
			t.Errorf("got %.80q", got)
		}
	})
}

// Pending notices follow the channel as it is when they leave: to its new
// address, or nowhere once it is removed.
func TestPendingNoticesFollowTheirChannel(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.edit(func(a *settings.All) {
			a.Notifications.Webhook = settings.Webhook{Enabled: true, URL: "https://" + hookHost}
		})
		h.answers(offline)
		d, stop := h.start()
		defer stop()
		d.Send(down("Down: web"))
		time.Sleep(time.Hour)
		h.edit(func(a *settings.All) {
			a.Notifications.Webhook = settings.Webhook{}
			a.Notifications.Ntfy.Server = "https://new.example.com"
		})
		h.answers(nil)
		time.Sleep(6 * time.Minute)
		if h.titles("new.example.com") != "Down: web" || h.titles(ntfyHost)+h.titles(hookHost) != "" || h.rows() != 0 {
			t.Errorf("new address got %q, old %q, webhook %q, %d rows left", h.titles("new.example.com"), h.titles(ntfyHost), h.titles(hookHost), h.rows())
		}
		if !strings.Contains(h.logs.String(), "removed or turned off") {
			t.Errorf("log:\n%s", h.logs.String())
		}
	})
}

// A full disk must not silence the alert about it.
func TestNoticeGoesOutWhenItCannotBeStored(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		if _, err := h.st.DB.Exec(`DROP TABLE notice_deliveries`); err != nil {
			t.Fatal(err)
		}
		d, stop := h.start()
		defer stop()
		d.Send(down("Down: disk"))
		time.Sleep(time.Second)
		if got := h.titles(ntfyHost); got != "Down: disk" {
			t.Errorf("got %q", got)
		}
	})
}

// Every field of a notice survives being stored: a new one has to be added
// to savedNotice.
func TestStoredNoticeIsWhole(t *testing.T) {
	n := Notification{Kind: "k", Title: "t", Message: "m", Severity: SeverityInfo, Tags: []string{"a"}, Click: "c", MonitorID: 1,
		At: time.Unix(1, 5).UTC(), Event: "e", AlertIDs: []int64{2}, Actions: []Action{{Action: "http", Label: "l", URL: "u", Method: "POST", Clear: true}},
		Priority: 3, Webhook: &WebhookEvent{ID: "i", Body: []byte("b")}, Monitor: "mon", Status: "down", RouteSeverity: SeverityCritical,
		bodyTemplated: true, peopleOnly: true}
	v := reflect.ValueOf(n)
	for i := range v.NumField() {
		if v.Field(i).IsZero() {
			t.Errorf("set %s in this test", v.Type().Field(i).Name)
		}
	}
	n.bodyTemplated = false // set while sending, never stored
	box, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	sealed, err := encodeNotice(box, n)
	if err != nil {
		t.Fatal(err)
	}
	if back, err := decodeNotice(box, sealed); err != nil || !reflect.DeepEqual(back, n) {
		t.Errorf("%v\n got %+v\nwant %+v", err, back, n)
	}
}

func TestResealPendingNotices(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.answers(offline)
		d, stop := h.start()
		d.Send(down("Down: web"))
		time.Sleep(time.Second)
		stop()
		now := secrets.Keys{Seal: [32]byte{2}}
		both, _ := secrets.New(now, secrets.Keys{Seal: [32]byte{1}})
		if err := Reseal(context.Background(), h.st.DB, both); err != nil {
			t.Fatal(err)
		}
		h.set.Box, _ = secrets.New(now)
		h.answers(nil)
		_, stop = h.start()
		time.Sleep(time.Second)
		stop()
		if got := h.titles(ntfyHost); got != "Down: web" {
			t.Errorf("got %q", got)
		}
	})
}

func TestLateNote(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		h.edit(func(a *settings.All) { a.General.Language = "es" })
		d := NewDispatcher(h.set, outbound.New(), false, slog.New(slog.DiscardHandler))
		day := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		d.now = func() time.Time { return day.Add(3 * time.Hour) }
		got := []string{d.lateNote(day.Add(time.Hour)), d.lateNote(day.Add(-time.Hour))}
		if want := []string{"Aviso con retraso, de las 01:00", "Aviso con retraso, de ayer a las 23:00"}; !slices.Equal(got, want) { // spanish:ok the translated note
			t.Errorf("got %q", got)
		}
	})
}

// ntfy behind a proxy that answers 502 while ntfy itself is down is as
// unreachable as with no network; so is a shoutrrr service.
func TestWhatCountsAsNotReached(t *testing.T) {
	bubble(t, func(t *testing.T, h *house) {
		out := outbound.New()
		out.Client = &http.Client{Transport: h}
		d := NewDispatcher(h.set, out, false, slog.New(slog.DiscardHandler))
		ntfy, _ := d.channel("ntfy")
		for code, want := range map[int]bool{502: false, 503: false, 429: false, 401: false, 500: true, 504: true, 400: true} {
			h.answers(func(string, ntfyMsg) (int, error) { return code, nil })
			if reached, err := d.try(context.Background(), ntfy, down("x")); reached != want || err == nil {
				t.Errorf("%d: reached %v, err %v", code, reached, err)
			}
		}
		for _, c := range []struct {
			err  error
			want bool
		}{{&net.OpError{Op: "dial", Err: errors.New("smtp://user:hunter2@mail refused")}, false}, {errors.New("550 mailbox unavailable"), true}} {
			sh := &Shoutrrr{ID: "a", URL: "smtp://user:hunter2@mail", Out: out, send: func(context.Context, string, string, map[string]string) error {
				return fmt.Errorf("sending: %w", c.err)
			}}
			reached, err := d.try(context.Background(), routed{Channel: sh}, down("x"))
			if reached != c.want || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("reached %v, err %v", reached, err)
			}
		}
	})
}
