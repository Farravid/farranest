package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"

	farranest "github.com/farravid/farranest"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/statuspage"
	"github.com/farravid/farranest/internal/store"
	"github.com/farravid/farranest/internal/uptime"
)

// The status page set to the panel's port must not keep the panel from
// starting, also when only one of them names the address.
func TestPanelWinsASharedPort(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, err := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	if err != nil {
		t.Fatal(err)
	}
	set, err := settings.Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Update(ctx, func(a *settings.All) error { a.StatusPage.Enabled = true; return nil }); err != nil {
		t.Fatal(err)
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(free.Addr().String())
	free.Close()
	local, all := "127.0.0.1:"+port, ":"+port
	for _, c := range [][2]string{{local, local}, {all, local}, {local, all}} {
		status, err := statuspage.New(&statuspage.Server{Addr: c[1], DB: st.DB, Views: func() []uptime.View { return nil }, Settings: set.Get,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, farranest.StatusAssets())
		if err != nil {
			t.Fatal(err)
		}
		ln, err := listen(c[0], set, status)
		if err != nil {
			t.Fatalf("panel on %s, page on %s: the panel does not start: %v", c[0], c[1], err)
		}
		if on, err := status.Listening(); on || err == nil {
			t.Errorf("panel on %s, page on %s: open %v, error %v", c[0], c[1], on, err)
		}
		ln.Close()
		status.Close()
	}
}
