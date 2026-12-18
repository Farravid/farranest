package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

func TestEgressIngestNamesAndRetention(t *testing.T) {
	f, clk := newFleet(t)
	ctx := context.Background()
	m := &mstate{name: "atlas", hostname: "atlas", os: "linux", chassis: "vm", power: "always", approval: "approved", local: true}
	if err := f.create(ctx, m); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.ms[m.id] = m
	f.mu.Unlock()
	full := "1b18bfb6222e0123456789abcdef0123456789abcdef0123456789abcdef0123"
	f.SetContainers(ctx, m.id, []agentproto.Container{{ID: full, Name: "jellyfin"}})

	now := clk.now().UnixMilli()
	f.IngestEgress(ctx, m.id, agentproto.Egress{From: now, To: now, Samples: 2, Flows: []agentproto.EgressFlow{
		{Container: full, Proto: "tcp", Remote: "142.70.42.42:443", Seen: 2, First: now, Last: now},
		{Unit: "tailscaled.service", Proto: "udp", Remote: "3.3.3.3:41641", Seen: 1, First: now, Last: now},
		{Container: "ffff00000000000000000000000000000000000000000000000000000000ffff", Proto: "tcp", Remote: "8.8.8.8:443", Seen: 1, First: now, Last: now},
	}})
	// a second report of the same flow adds up
	f.IngestEgress(ctx, m.id, agentproto.Egress{From: now + 30000, To: now + 30000, Samples: 2, Flows: []agentproto.EgressFlow{
		{Container: full, Proto: "tcp", Remote: "142.70.42.42:443", Seen: 2, First: now + 30000, Last: now + 30000},
	}})

	v, ok := f.Egress(ctx)[m.id]
	if !ok {
		t.Fatal("machine not watched")
	}
	jf := v.Owners["container:jellyfin"]
	if len(jf) != 1 || jf[0].Seen != 4 || jf[0].First.UnixMilli() != now || jf[0].Last.UnixMilli() != now+30000 {
		t.Fatalf("jellyfin: %+v", jf)
	}
	if len(v.Owners["unit:tailscaled.service"]) != 1 {
		t.Fatalf("unit: %+v", v.Owners)
	}
	if len(v.Owners["container:ffff00000000"]) != 1 {
		t.Fatalf("unknown container keeps its short id: %+v", v.Owners)
	}
	if v.Since.UnixMilli() != now {
		t.Fatalf("since %v", v.Since)
	}

	clk.add(EgressRetention + time.Hour)
	f.pruneEgress(ctx)
	v = f.Egress(ctx)[m.id]
	if len(v.Owners) != 0 {
		t.Fatalf("expired flows still there: %+v", v.Owners)
	}
}
