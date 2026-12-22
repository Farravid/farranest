package settings

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"

	"github.com/farravid/farranest/internal/store"
)

// ErrManaged: the configuration file decides that setting.
var ErrManaged = errors.New("managed")

// Managed names the notification settings the configuration file decides.
type Managed struct {
	QuietHours bool     `json:"quietHours"`
	Ntfy       bool     `json:"ntfy"`
	Channels   []string `json:"channels,omitempty"` // ids in Notifications.Shoutrrr
}

func channel(n Notifications, id string) (ShoutrrrConf, bool) {
	i := slices.IndexFunc(n.Shoutrrr, func(c ShoutrrrConf) bool { return c.ID == id })
	if i < 0 {
		return ShoutrrrConf{}, false
	}
	return n.Shoutrrr[i], true
}

func (m Managed) same(a, b Notifications) bool {
	if m.QuietHours && a.Quiet != b.Quiet || m.Ntfy && a.Ntfy != b.Ntfy {
		return false
	}
	for _, id := range m.Channels {
		x, okX := channel(a, id)
		y, okY := channel(b, id)
		if okX != okY || x != y {
			return false
		}
	}
	return true
}

// keep is n with the managed parts of cur.
func (m Managed) keep(n, cur Notifications) Notifications {
	if m.QuietHours {
		n.Quiet = cur.Quiet
	}
	if m.Ntfy {
		n.Ntfy = cur.Ntfy
	}
	n.Shoutrrr = slices.Clone(n.Shoutrrr)
	for _, id := range m.Channels {
		c, ok := channel(cur, id)
		if !ok {
			continue
		}
		if i := slices.IndexFunc(n.Shoutrrr, func(x ShoutrrrConf) bool { return x.ID == id }); i >= 0 {
			n.Shoutrrr[i] = c
		} else {
			n.Shoutrrr = append(n.Shoutrrr, c)
		}
	}
	return n
}

// Managed is what the configuration file decides now.
func (s *Service) Managed() Managed {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.managed
}

// SetManaged marks what the file decides without changing any value.
func (s *Service) SetManaged(m Managed) {
	s.mu.Lock()
	s.managed = m
	s.mu.Unlock()
}

// ManagedUpdate changes managed settings inside a transaction of the caller.
// The settings stay locked between Begin and End.
type ManagedUpdate struct {
	S       *Service
	Managed Managed
	Change  func(*All) error
	// Dirty: after Begin, whether Change changes the notification settings
	// or who decides them.
	Dirty bool
	next  All
}

func (u *ManagedUpdate) Begin() error {
	u.S.mu.Lock()
	u.next = u.S.cur.clone()
	u.next.Notifications.Shoutrrr = slices.Clone(u.next.Notifications.Shoutrrr)
	if err := u.Change(&u.next); err != nil {
		u.S.mu.Unlock()
		return err
	}
	u.Dirty = !reflect.DeepEqual(u.next.Notifications, u.S.cur.Notifications) || !reflect.DeepEqual(u.Managed, u.S.managed)
	return nil
}

func (u *ManagedUpdate) Write(ctx context.Context, tx *sql.Tx) error {
	return store.PutJSONTx(ctx, tx, key, u.next)
}

func (u *ManagedUpdate) End(committed bool) {
	if committed {
		u.S.cur, u.S.managed = u.next, u.Managed
	}
	u.S.mu.Unlock()
}

// Changed runs the OnChange callbacks. End does not: its caller may hold
// locks they need.
func (s *Service) Changed() {
	s.mu.RLock()
	cur, subs := s.cur, slices.Clone(s.sub)
	s.mu.RUnlock()
	for _, f := range subs {
		f(cur)
	}
}
