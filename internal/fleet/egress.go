package fleet

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// EgressRetention is how long a connection stays on record after it was last seen.
const EgressRetention = 7 * 24 * time.Hour

// EgressFlow is one public endpoint an owner was seen connected to.
type EgressFlow struct {
	Proto  string    `json:"proto"`
	Remote string    `json:"remote"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	Seen   int       `json:"seen"`
}

// EgressView is what one machine's agent has seen go out to public addresses.
type EgressView struct {
	Since time.Time // first report kept (start of the observation)
	Last  time.Time // latest report
	// Owners: "container:<name>", "unit:<name>" or "process:<name>".
	Owners map[string][]EgressFlow
}

// IngestEgress stores one report. Container ids are turned into names with
// the machine's last container snapshot (on the hub's own host, the one read
// from Docker).
func (f *Fleet) IngestEgress(ctx context.Context, id int64, e agentproto.Egress) {
	f.mu.Lock()
	m := f.ms[id]
	names := map[string]string{}
	if m != nil {
		for _, c := range m.containers {
			names[c.ID] = c.Name
		}
	}
	f.mu.Unlock()
	if m == nil || e.Samples == 0 {
		return
	}
	name := func(cid string) string {
		if n, ok := names[cid]; ok {
			return n
		}
		for full, n := range names { // snapshots may carry the short id
			if len(full) >= 12 && (strings.HasPrefix(cid, full) || strings.HasPrefix(full, cid)) {
				return n
			}
		}
		if len(cid) > 12 {
			return cid[:12]
		}
		return cid
	}
	tx, err := f.DB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	tx.ExecContext(ctx, `INSERT INTO egress_watch(machine_id,since,last_at) VALUES(?,?,?)
		ON CONFLICT(machine_id) DO UPDATE SET last_at=excluded.last_at`, id, e.From, e.To)
	for _, fl := range e.Flows {
		kind, owner := "process", fl.Process
		switch {
		case fl.Container != "":
			kind, owner = "container", name(fl.Container)
		case fl.Unit != "":
			kind, owner = "unit", fl.Unit
		}
		if owner == "" || fl.Remote == "" {
			continue
		}
		tx.ExecContext(ctx, `INSERT INTO egress_flows(machine_id,owner_kind,owner,proto,remote,first_at,last_at,seen) VALUES(?,?,?,?,?,?,?,?)
			ON CONFLICT(machine_id,owner_kind,owner,proto,remote) DO UPDATE SET
			  first_at=min(first_at,excluded.first_at), last_at=max(last_at,excluded.last_at), seen=seen+excluded.seen`,
			id, kind, owner, fl.Proto, fl.Remote, fl.First, fl.Last, fl.Seen)
	}
	tx.Commit()
}

// Egress returns, per machine that reports it, what was seen in the retention window.
func (f *Fleet) Egress(ctx context.Context) map[int64]EgressView {
	out := map[int64]EgressView{}
	rows, err := f.DB.QueryContext(ctx, `SELECT machine_id,since,last_at FROM egress_watch`)
	if err != nil {
		return out
	}
	for rows.Next() {
		var id, since, last int64
		if rows.Scan(&id, &since, &last) == nil {
			out[id] = EgressView{Since: time.UnixMilli(since), Last: time.UnixMilli(last), Owners: map[string][]EgressFlow{}}
		}
	}
	rows.Close()
	cut := f.clock().Add(-EgressRetention).UnixMilli()
	rows, err = f.DB.QueryContext(ctx, `SELECT machine_id,owner_kind,owner,proto,remote,first_at,last_at,seen FROM egress_flows WHERE last_at>=?`, cut)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, first, last int64
		var kind, owner string
		var fl EgressFlow
		if rows.Scan(&id, &kind, &owner, &fl.Proto, &fl.Remote, &first, &last, &fl.Seen) != nil {
			continue
		}
		v, ok := out[id]
		if !ok {
			continue
		}
		fl.First, fl.Last = time.UnixMilli(first), time.UnixMilli(last)
		v.Owners[kind+":"+owner] = append(v.Owners[kind+":"+owner], fl)
	}
	for _, v := range out {
		for _, fs := range v.Owners {
			sort.Slice(fs, func(i, j int) bool { return fs[i].Seen > fs[j].Seen })
		}
	}
	return out
}

func (f *Fleet) pruneEgress(ctx context.Context) {
	f.DB.ExecContext(ctx, `DELETE FROM egress_flows WHERE last_at<?`, f.clock().Add(-EgressRetention).UnixMilli())
}
