package fleet

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
)

func fleetOf(t testing.TB, f *Fleet, c *clock, machines, containers int) {
	t.Helper()
	ctx := context.Background()
	for i := range machines {
		id, err := f.PutDemoMachine(ctx, DemoMachine{Name: fmt.Sprintf("host-%02d", i), OS: "linux", Power: "always", Approval: "approved", Fingerprint: fmt.Sprint("fp", i), LastSeen: c.now()})
		if err != nil {
			t.Fatal(err)
		}
		var list []agentproto.Container
		for n := range containers {
			list = append(list, agentproto.Container{Name: fmt.Sprintf("app-%02d", n), State: "running"})
		}
		f.SetContainers(ctx, id, list)
	}
}

func TestMachinesAreTheSameTogetherAndAlone(t *testing.T) {
	f, c := newFleet(t)
	fleetOf(t, f, c, 3, 4)
	check := func(when string, total int) {
		t.Helper()
		all := f.Machines()
		if len(all) != total {
			t.Fatalf("%s: %d machines, want %d", when, len(all), total)
		}
		for _, m := range all {
			if one, ok := f.Machine(m.ID); !ok || !reflect.DeepEqual(one, m) {
				t.Fatalf("%s: %s differs:\n%+v\n%+v", when, m.Name, m, one)
			}
		}
	}
	total := len(f.Machines())
	check("at first", total)
	views := f.Engine.Views()
	if err := f.Engine.Delete(context.Background(), views[0].ID); err == nil {
		check("a monitor deleted", total)
	}
}

func BenchmarkMachines(b *testing.B) {
	f, c := newFleet(b)
	fleetOf(b, f, c, 10, 30)
	b.ReportAllocs()
	for b.Loop() {
		f.Machines()
	}
}
