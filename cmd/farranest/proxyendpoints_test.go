package main

import (
	"context"
	"testing"

	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// The updater proxy is an optional compose profile with a default address: the
// self-check probes it only once in-place updates are on.
func TestSelfCheckSkipsUpdaterProxyUntilUsed(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	set, err := settings.Load(ctx, st, box, "tcp://socket-proxy:2375")
	if err != nil {
		t.Fatal(err)
	}
	e := proxyEndpoints(&config.Config{DockerUpdaterHost: "tcp://socket-proxy-updater:2375"}, set)
	if got := e.Updater(); got != "" {
		t.Fatalf("probes the updater proxy with in-place updates off: %q", got)
	}
	if _, err := set.Update(ctx, func(a *settings.All) error { a.Updates.InPlace = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := e.Updater(); got != "tcp://socket-proxy-updater:2375" {
		t.Fatalf("does not probe the updater proxy in use: %q", got)
	}
}
