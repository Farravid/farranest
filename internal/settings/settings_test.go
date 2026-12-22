package settings

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
)

func TestKeyCopiedWithNewlineStillWorks(t *testing.T) {
	box, err := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{Box: box}

	sealed, _ := s.Seal(FieldAIKey, "clave\n")
	if got := s.Reveal(FieldAIKey, sealed); got != "clave" {
		t.Fatalf("Seal+Reveal = %q, want %q", got, "clave")
	}
	// Stored before Seal trimmed.
	old, _ := box.Seal(FieldAIKey, " clave\n")
	if got := s.Reveal(FieldAIKey, old); got != "clave" {
		t.Fatalf("Reveal(old) = %q, want %q", got, "clave")
	}
}

// A new install does nothing on its own: the pilot is paused with every
// rule on «ask», and the AI (the vigilante's switch) is off.
func TestNewInstallAutomationOff(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	s, err := Load(context.Background(), st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	a := s.Get()
	if !a.Pilot.Paused {
		t.Fatal("the pilot starts running")
	}
	for _, id := range PilotActions {
		if m := a.Pilot.Mode(id); m != "ask" {
			t.Fatalf("%s: %s", id, m)
		}
	}
	if a.AI.Enabled || len(a.AI.Conns) != 0 {
		t.Fatalf("AI (and with it the vigilante) starts on: %+v", a.AI)
	}
}

func TestQuietHoursActive(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	night := QuietHours{Enabled: true, From: "22:00", To: "07:00"}
	for _, c := range []struct {
		q    QuietHours
		t    string
		tz   string
		want bool
	}{
		{night, "2026-12-19T23:30:00Z", "Etc/UTC", true},
		{night, "2026-12-19T06:59:00Z", "Etc/UTC", true},
		{night, "2026-12-19T07:00:00Z", "Etc/UTC", false},
		{night, "2026-12-19T12:00:00Z", "Etc/UTC", false},
		{night, "2026-12-19T13:30:00Z", "Asia/Tokyo", true}, // 22:30 in Tokyo
		{QuietHours{Enabled: true, From: "13:00", To: "15:00"}, "2026-12-19T14:00:00Z", "Etc/UTC", true},
		{QuietHours{Enabled: true, From: "13:00", To: "15:00"}, "2026-12-19T16:00:00Z", "Etc/UTC", false},
		{QuietHours{Enabled: false, From: "00:00", To: "23:59"}, "2026-12-19T12:00:00Z", "Etc/UTC", false},
		{QuietHours{Enabled: true, From: "08:00", To: "08:00"}, "2026-12-19T08:00:00Z", "Etc/UTC", false},
	} {
		if got := c.q.Active(at(c.t), c.tz); got != c.want {
			t.Errorf("%+v at %s in %s = %v, want %v", c.q, c.t, c.tz, got, c.want)
		}
	}
}

// Settings sealed by Farranest 0.x (v1, no field) are resealed as v2 for
// their field at start, and still read the same.
func TestResealLegacySettings(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const pass = "a-long-random-key-for-the-tests-0001"
	k := secrets.KeysFrom(pass)
	v1 := sealV1(t, k.Legacy, "tk_old")
	all := Defaults("")
	all.Notifications.Ntfy.Token = v1
	all.Updates.Git.Token = v1
	if err := st.PutJSON(context.Background(), key, all); err != nil {
		t.Fatal(err)
	}
	box, _ := secrets.New(k)
	s, err := Load(context.Background(), st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.ResealLegacy(context.Background()); err != nil || n != 0 {
		t.Fatalf("reseal: %d %v", n, err)
	}
	box.CloseFallbacks()
	got := s.Get()
	if secrets.IsLegacy(got.Notifications.Ntfy.Token) || s.Reveal(FieldNtfyToken, got.Notifications.Ntfy.Token) != "tk_old" ||
		s.Reveal(FieldGitToken, got.Updates.Git.Token) != "tk_old" {
		t.Fatalf("not resealed: %+v", got.Notifications.Ntfy)
	}
	// Bound to its field now: the git token does not open as the ntfy token.
	if s.Reveal(FieldNtfyToken, got.Updates.Git.Token) != "" {
		t.Fatal("a resealed value opens in another field")
	}
}

// A Proxmox token secret saved by 0.x (v1) is resealed for its own field.
func TestResealLegacyProxmoxSecret(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	k := secrets.KeysFrom("an-install-of-version-zero-key-0002")
	all := Defaults("")
	all.Proxmox.Secret = sealV1(t, k.Legacy, "00000000-0000-4000-8000-000000000001")
	if err := st.PutJSON(context.Background(), key, all); err != nil {
		t.Fatal(err)
	}
	box, _ := secrets.New(k)
	s, err := Load(context.Background(), st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.ResealLegacy(context.Background()); err != nil || n != 0 {
		t.Fatalf("reseal: %d %v", n, err)
	}
	box.CloseFallbacks()
	got := s.Get().Proxmox.Secret
	if secrets.IsLegacy(got) || s.Reveal(FieldProxmoxSecret, got) != "00000000-0000-4000-8000-000000000001" {
		t.Fatalf("proxmox secret not resealed: %q", got)
	}
	if s.Reveal(FieldNtfyToken, got) != "" {
		t.Fatal("the proxmox secret opens in another field")
	}
}

// Every sealed setting is in the reseal list: one left out would stop opening
// after a key change.
func TestSealedCoversProxySecret(t *testing.T) {
	a := Defaults("")
	a.Auth.Proxy.Secret = "sealed"
	for _, r := range sealed(&a) {
		if r.field == FieldAuthProxySecret && *r.v == "sealed" {
			return
		}
	}
	t.Fatal("the proxy secret is not resealed on a key change")
}
