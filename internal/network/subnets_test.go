package network

import (
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/settings"
)

const (
	home = "192.0.2.0/24"
	iot  = "198.51.100.0/24"
)

var (
	laptop = dev("aa:00:00:00:00:01", "192.0.2.10", false)
	plug   = dev("aa:00:00:00:00:02", "198.51.100.11", false)
	bulb   = dev("aa:00:00:00:00:03", "198.51.100.12", false)
	cam    = dev("aa:00:00:00:00:04", "198.51.100.13", false)
)

func (e *env) configure(t *testing.T, subnets ...string) {
	t.Helper()
	if _, err := e.svc.Settings.Update(e.ctx, func(a *settings.All) error { a.Network.Subnets = subnets; return nil }); err != nil {
		t.Fatal(err)
	}
}

// sweep ingests a sweep of the configured subnets and returns the notices it
// sent, as «kind message».
func (e *env) sweep(t *testing.T, errs []string, ds ...agentproto.ScanDevice) []string {
	t.Helper()
	before := len(e.rec.all())
	if err := e.svc.Ingest(e.ctx, agentproto.ScanResult{Subnets: e.svc.Settings.Get().Network.Subnets, Errors: errs, Devices: ds}); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range e.rec.all()[before:] {
		out = append(out, fmt.Sprintf("%s %s %s", n.Kind, n.Title, n.Message))
	}
	return out
}

func wantNotices(t *testing.T, got []string, want ...string) {
	t.Helper()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = strings.HasPrefix(got[i], want[i])
	}
	if !ok {
		t.Fatalf("notices %q, want %q", got, want)
	}
}

func TestAddedSubnetSendsOneNotice(t *testing.T) {
	e := newEnv(t)
	e.configure(t, home)
	wantNotices(t, e.sweep(t, nil, laptop))
	e.configure(t, home, iot)
	// Its interface is not up yet: nothing there, and that is not its sweep.
	wantNotices(t, e.sweep(t, nil, laptop))
	stranger := dev("aa:00:00:00:00:09", "192.0.2.99", false)
	got := e.sweep(t, nil, laptop, plug, bulb, stranger)
	wantNotices(t, got, "subnet_added New subnet on the network scanner: "+iot+" Devices found there and marked as known: 2. Look at the list", "unknown_device")
	if !e.get(t, plug.MAC).Known || !e.get(t, bulb.MAC).Known {
		t.Error("what was already in the subnet is not known")
	}
	if e.get(t, stranger.MAC).Known {
		t.Error("a new device of a subnet from before became known")
	}
	wantNotices(t, e.sweep(t, nil, laptop, plug, bulb, cam), "unknown_device")
}

func TestAddedSubnetWaitsForAGoodSweep(t *testing.T) {
	e := newEnv(t)
	e.configure(t, home)
	e.sweep(t, nil, laptop)
	e.configure(t, home, iot)
	wantNotices(t, e.sweep(t, []string{"ARP on " + iot + ": timeout"}, laptop, cam), "unknown_device")
	wantNotices(t, e.sweep(t, nil, laptop, cam, plug), "subnet_added")
	if e.get(t, cam.MAC).Known {
		t.Error("a device already marked as unknown became known")
	}
}

func TestSubnetPutBackIsNew(t *testing.T) {
	e := newEnv(t)
	e.configure(t, home, iot)
	e.sweep(t, nil, laptop, plug)
	e.configure(t, home)
	e.sweep(t, nil, laptop)
	e.configure(t, home, iot)
	wantNotices(t, e.sweep(t, nil, laptop, plug, bulb), "subnet_added")
}

// Farranest is updated from a version that did not keep the known subnets.
func TestSubnetsFromBeforeAnUpdateAreNotNew(t *testing.T) {
	for _, configured := range []bool{true, false} {
		e := newEnv(t)
		e.configure(t, home, iot)
		e.sweep(t, nil, laptop, plug)
		e.svc.DB.Exec(`DELETE FROM kv WHERE key=?`, kvSubnets)
		if !configured { // the scanner's own networks, from its last sweep
			e.configure(t)
		}
		if err := e.svc.Start(e.ctx); err != nil {
			t.Fatal(err)
		}
		e.configure(t, home, iot, "203.0.113.0/24")
		wantNotices(t, e.sweep(t, nil, laptop, plug, bulb, dev("aa:00:00:00:00:05", "203.0.113.5", false)),
			"subnet_added New subnet on the network scanner: 203.0.113.0/24 Devices found there and marked as known: 1.", "unknown_device")
	}
}

// One of the scanner's own networks that drops and returns is not new.
func TestOwnNetworkThatReturnsIsNotNew(t *testing.T) {
	e := newEnv(t)
	own := func(subnets []string, ds ...agentproto.ScanDevice) []string {
		before := len(e.rec.all())
		if err := e.svc.Ingest(e.ctx, agentproto.ScanResult{Subnets: subnets, Devices: ds}); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, n := range e.rec.all()[before:] {
			out = append(out, n.Kind)
		}
		return out
	}
	own([]string{home, iot}, laptop, plug)
	own([]string{home}, laptop)
	wantNotices(t, own([]string{home, iot}, laptop, plug, bulb), "unknown_device")
}

// A larger subnet around a known one only makes known what is outside it.
func TestWidenedSubnet(t *testing.T) {
	e := newEnv(t)
	e.configure(t, "198.51.100.0/25")
	e.sweep(t, nil, plug)
	e.configure(t, iot)
	wantNotices(t, e.sweep(t, nil, plug, bulb, dev("aa:00:00:00:00:05", "198.51.100.200", false)), "subnet_added", "unknown_device")
	if e.get(t, bulb.MAC).Known {
		t.Error("a new device of the part already swept became known")
	}
}

// With another mask, what was already swept is not new, also when the first
// sweeps after the change fail or find nothing.
func TestSubnetWithAnotherMask(t *testing.T) {
	const half = "198.51.100.0/25"
	for _, c := range [][2]string{{iot, half}, {half, iot}} {
		for name, first := range map[string][]string{"failed": {"ARP on " + c[1] + ": timeout"}, "empty": nil} {
			t.Run(c[0]+" to "+c[1]+" "+name, func(t *testing.T) {
				e := newEnv(t)
				e.configure(t, c[0])
				e.sweep(t, nil, plug)
				e.configure(t, c[1])
				e.sweep(t, first)
				wantNotices(t, e.sweep(t, nil, plug, bulb), "unknown_device")
			})
		}
	}
}

// The first sweep of an added subnet that cannot be saved whole is as if it
// had not happened: the next one tells of its devices.
func TestAddedSubnetCutHalfway(t *testing.T) {
	e := newEnv(t)
	e.configure(t, home)
	e.sweep(t, nil, laptop)
	e.configure(t, home, iot)
	if _, err := e.svc.DB.Exec(`CREATE TRIGGER cut BEFORE UPDATE ON kv WHEN NEW.key='` + kvSubnets + `' BEGIN SELECT RAISE(FAIL, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Ingest(e.ctx, agentproto.ScanResult{Subnets: []string{home, iot}, Devices: []agentproto.ScanDevice{laptop, plug, bulb}}); err == nil {
		t.Fatal("the sweep was saved")
	}
	if _, err := e.svc.DB.Exec(`DROP TRIGGER cut`); err != nil {
		t.Fatal(err)
	}
	wantNotices(t, e.sweep(t, nil, laptop, plug, bulb), "subnet_added New subnet on the network scanner: "+iot+" Devices found there and marked as known: 2.")
}
