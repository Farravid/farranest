package uptime

import (
	"context"
	"database/sql"
	"time"
)

type Point struct {
	T       int64    `json:"t"` // epoch ms, start of the bucket
	Latency *float64 `json:"latency"`
	Min     *float64 `json:"min"`
	Max     *float64 `json:"max"`
	Up      *float64 `json:"up"` // percent of checks up or degraded in the bucket
	Status  Status   `json:"status"`
}

type History struct {
	Resolution string  `json:"resolution"`
	Points     []Point `json:"points"`
}

func worst(down, degraded, up, maintenance int64) Status {
	switch {
	case down > 0:
		return StatusDown
	case degraded > 0:
		return StatusDegraded
	case up > 0:
		return StatusUp
	case maintenance > 0:
		return StatusMaintenance
	}
	return StatusUnknown
}

// LoadHistory returns chart points: 24h by 5 min, 7d by 15 min, 30d by hour, 1y by day.
func LoadHistory(ctx context.Context, db *sql.DB, id int64, rng string, now time.Time) (History, error) {
	var h History
	var q string
	var args []any
	switch rng {
	case "7d":
		h.Resolution = "15m"
		q = `SELECT t, lat_avg, lat_min, lat_max, up_n, degraded_n, down_n, maint_n FROM rollups WHERE monitor_id=? AND res=900 AND t>=? ORDER BY t`
		args = []any{id, now.Add(-7 * 24 * time.Hour).UnixMilli()}
	case "30d":
		h.Resolution = "1h"
		q = `SELECT t, lat_avg, lat_min, lat_max, up_n, degraded_n, down_n, maint_n FROM rollups WHERE monitor_id=? AND res=3600 AND t>=? ORDER BY t`
		args = []any{id, now.Add(-30 * 24 * time.Hour).UnixMilli()}
	case "1y":
		h.Resolution = "1d"
		q = `SELECT (t/86400000)*86400000 AS b, sum(lat_avg*n)/sum(CASE WHEN lat_avg IS NOT NULL THEN n END), min(lat_min), max(lat_max), sum(up_n), sum(degraded_n), sum(down_n), sum(maint_n)
			FROM rollups WHERE monitor_id=? AND res=3600 AND t>=? GROUP BY b ORDER BY b`
		args = []any{id, now.Add(-365 * 24 * time.Hour).UnixMilli()}
	default:
		h.Resolution = "5m"
		q = `SELECT (t/300000)*300000 AS b, avg(latency), min(latency), max(latency),
			sum(status='up'), sum(status='degraded'), sum(status='down'), sum(status='maintenance')
			FROM heartbeats WHERE monitor_id=? AND t>=? GROUP BY b ORDER BY b`
		args = []any{id, now.Add(-24 * time.Hour).UnixMilli()}
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	h.Points = []Point{}
	for rows.Next() {
		var p Point
		var avg, mn, mx sql.NullFloat64
		var up, deg, down, maint int64
		if err := rows.Scan(&p.T, &avg, &mn, &mx, &up, &deg, &down, &maint); err != nil {
			return h, err
		}
		if avg.Valid {
			a, b, c := round1(avg.Float64), round1(mn.Float64), round1(mx.Float64)
			p.Latency, p.Min, p.Max = &a, &b, &c
		}
		if total := up + deg + down; total > 0 {
			v := round1(100 * float64(up+deg) / float64(total))
			p.Up = &v
		}
		p.Status = worst(down, deg, up, maint)
		h.Points = append(h.Points, p)
	}
	return h, rows.Err()
}

func round1(v float64) float64 { return float64(int64(v*10+0.5)) / 10 }

func Heartbeats(ctx context.Context, db *sql.DB, id int64, limit int) ([]Heartbeat, error) {
	rows, err := db.QueryContext(ctx, `SELECT t,status,latency,message FROM heartbeats WHERE monitor_id=? ORDER BY t DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Heartbeat{}
	for rows.Next() {
		var hb Heartbeat
		if err := scanHeartbeat(rows, &hb); err != nil {
			return nil, err
		}
		out = append(out, hb)
	}
	reverse(out)
	return out, rows.Err()
}

// HeartbeatsAll is Heartbeats for every monitor in one query: the latest
// `limit` checks of each, oldest first. A monitor without checks has no entry.
func HeartbeatsAll(ctx context.Context, db *sql.DB, limit int) (map[int64][]Heartbeat, error) {
	// The subquery takes each monitor's latest rows straight from the
	// (monitor_id, t) index, so it does not read the whole table.
	rows, err := db.QueryContext(ctx, `SELECT m.id,h.t,h.status,h.latency,h.message FROM monitors m
		JOIN heartbeats h ON h.rowid IN (SELECT rowid FROM heartbeats WHERE monitor_id=m.id ORDER BY t DESC LIMIT ?)
		ORDER BY m.id, h.t DESC`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Heartbeat{}
	for rows.Next() {
		var id int64
		var hb Heartbeat
		if err := scanHeartbeat(rows, &hb, &id); err != nil {
			return nil, err
		}
		out[id] = append(out[id], hb)
	}
	for _, hbs := range out {
		reverse(hbs)
	}
	return out, rows.Err()
}

// scanHeartbeat reads t,status,latency,message; with an id, monitor_id comes first.
func scanHeartbeat(rows *sql.Rows, hb *Heartbeat, id ...*int64) error {
	var lat sql.NullFloat64
	var st string
	dest := []any{&hb.T, &st, &lat, &hb.Message}
	if len(id) > 0 {
		dest = append([]any{id[0]}, dest...)
	}
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	hb.Status = Status(st)
	if lat.Valid {
		v := lat.Float64
		hb.Latency = &v
	}
	return nil
}

func reverse(s []Heartbeat) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

func Incidents(ctx context.Context, db *sql.DB, monitorID int64, limit int) ([]Incident, error) {
	return queryIncidents(ctx, db, monitorID, 0, 0, limit)
}

// MachineIncidents are the incidents of every monitor tied to a machine: its
// own check, thresholds, disks, jobs and units.
func MachineIncidents(ctx context.Context, db *sql.DB, machineID int64, limit int) ([]Incident, error) {
	return queryIncidents(ctx, db, 0, machineID, 0, limit)
}

// IncidentByID returns one incident (deleted monitors included, for agent links).
func IncidentByID(ctx context.Context, db *sql.DB, id int64) (*Incident, error) {
	out, err := queryIncidents(ctx, db, 0, 0, id, 1)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, sql.ErrNoRows
	}
	return &out[0], nil
}

func queryIncidents(ctx context.Context, db *sql.DB, monitorID, machineID, id int64, limit int) ([]Incident, error) {
	q := `SELECT i.id,i.monitor_id,json_extract(m.config,'$.name'),i.status,i.started_at,i.ended_at,i.cause,i.kind,i.message,i.notified,i.suppressed_by,i.end_reason,i.acked_at,i.acked_by,i.silenced_until
		FROM incidents i JOIN monitors m ON m.id=i.monitor_id WHERE 1=1`
	args := []any{}
	if id != 0 {
		q += ` AND i.id=?`
		args = append(args, id)
	} else {
		q += ` AND m.deleted_at IS NULL`
	}
	if monitorID != 0 {
		q += ` AND i.monitor_id=?`
		args = append(args, monitorID)
	}
	if machineID != 0 {
		q += ` AND json_extract(m.config,'$.machineId')=?`
		args = append(args, machineID)
	}
	// The open ones always fit in the limit, however old they are; the list is still newest first.
	q = `SELECT * FROM (` + q + ` ORDER BY i.ended_at IS NOT NULL, i.started_at DESC LIMIT ?) ORDER BY started_at DESC`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Incident{}
	for rows.Next() {
		var in Incident
		var st string
		var started int64
		var ended, sup, acked, silenced sql.NullInt64
		if err := rows.Scan(&in.ID, &in.MonitorID, &in.MonitorName, &st, &started, &ended, &in.Cause, &in.Kind, &in.Message, &in.Notified, &sup, &in.EndReason, &acked, &in.AckedBy, &silenced); err != nil {
			return nil, err
		}
		in.Status = Status(st)
		in.StartedAt = time.UnixMilli(started)
		if ended.Valid {
			t := time.UnixMilli(ended.Int64)
			in.EndedAt = &t
		}
		if sup.Valid {
			v := sup.Int64
			in.SuppressedBy = &v
		}
		if acked.Valid {
			t := time.UnixMilli(acked.Int64)
			in.AckedAt = &t
		}
		if silenced.Valid {
			t := time.UnixMilli(silenced.Int64)
			in.SilencedUntil = &t
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// Outage is an incident in which a monitor was down.
type Outage struct {
	MonitorID int64
	Start     time.Time
	End       *time.Time // nil: still open
	Parent    int64      // the monitor whose outage silenced this one, or 0
}

// OutagesBetween returns the outages that overlap [from, to), oldest first.
// Without a failed check outside maintenance in that period it is not one. The
// raw checks are read for the hours that are not in the rollups yet.
func OutagesBetween(ctx context.Context, db *sql.DB, from, to time.Time) ([]Outage, error) {
	rows, err := db.QueryContext(ctx, `SELECT i.monitor_id,i.started_at,i.ended_at,coalesce(i.suppressed_by,0) FROM incidents i
		WHERE i.status='down' AND i.started_at<?2 AND (i.ended_at IS NULL OR i.ended_at>?1) AND (
			EXISTS (SELECT 1 FROM rollups r WHERE r.monitor_id=i.monitor_id AND r.res=3600 AND r.down_n>0
				AND r.t>max(?1,i.started_at)-3600000 AND r.t<min(?2,coalesce(i.ended_at,?2)))
			OR EXISTS (SELECT 1 FROM heartbeats h WHERE h.monitor_id=i.monitor_id AND h.status='down'
				AND h.t>=max(?1,i.started_at) AND h.t<min(?2,coalesce(i.ended_at,?2))))
		ORDER BY i.started_at`, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Outage
	for rows.Next() {
		var o Outage
		var start int64
		var end sql.NullInt64
		if err := rows.Scan(&o.MonitorID, &start, &end, &o.Parent); err != nil {
			return nil, err
		}
		o.Start = time.UnixMilli(start)
		if end.Valid {
			t := time.UnixMilli(end.Int64)
			o.End = &t
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Compact aggregates raw heartbeats into 15 min and 1 h buckets and applies
// retention: raw 48 h, 15 min 30 days, 1 h 1 year. Idempotent. With catchUp it
// first adds, from the raw checks kept, the buckets that no earlier run
// wrote because the hub stopped before it could. It never replaces one of
// those: the raw checks of the oldest may be half deleted.
func Compact(ctx context.Context, db *sql.DB, now time.Time, catchUp bool) error {
	for _, res := range []int64{900, 3600} {
		width := res * 1000
		to := (now.UnixMilli() / width) * width
		from := to - 3*width
		if res == 900 {
			from = to - 8*width
		}
		if catchUp {
			// From the newest bucket on: adding up two days of checks again on
			// every start would hold the write lock for seconds.
			var last int64
			if err := db.QueryRowContext(ctx, `SELECT coalesce(max(t),0) FROM rollups WHERE res=?`, res).Scan(&last); err != nil {
				return err
			}
			if err := rollUp(ctx, db, "IGNORE", res, last, from); err != nil {
				return err
			}
		}
		if err := rollUp(ctx, db, "REPLACE", res, from, to); err != nil {
			return err
		}
	}
	ms := now.UnixMilli()
	stmts := []struct {
		q   string
		arg int64
	}{
		{`DELETE FROM heartbeats WHERE t<?`, ms - 48*3600*1000},
		{`DELETE FROM rollups WHERE res=900 AND t<?`, ms - 30*24*3600*1000},
		{`DELETE FROM rollups WHERE res=3600 AND t<?`, ms - 365*24*3600*1000},
		{`DELETE FROM monitors WHERE deleted_at IS NOT NULL AND deleted_at<?`, ms - 30*24*3600*1000},
	}
	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s.q, s.arg); err != nil {
			return err
		}
	}
	return nil
}

// rollUp writes the buckets of res seconds of the raw checks in [from, to).
func rollUp(ctx context.Context, db *sql.DB, onConflict string, res, from, to int64) error {
	width := res * 1000
	_, err := db.ExecContext(ctx, `INSERT OR `+onConflict+` INTO rollups(monitor_id,res,t,n,lat_min,lat_avg,lat_max,up_n,degraded_n,down_n,other_n,maint_n)
		SELECT monitor_id, ?, (t/?)*?, count(*), min(latency), avg(latency), max(latency),
			sum(status='up'), sum(status='degraded'), sum(status='down'), sum(status NOT IN ('up','degraded','down')), sum(status='maintenance')
		FROM heartbeats WHERE t>=? AND t<? GROUP BY monitor_id, (t/?)`, res, width, width, from, to, width)
	return err
}

func (e *Engine) compactLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	catchUp := true
	for {
		if e.Self != nil {
			e.Self.Learn(ctx)
		}
		if err := Compact(ctx, e.DB, time.Now(), catchUp); err == nil {
			catchUp = false
		} else if ctx.Err() == nil {
			e.Log.Warn("compact", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Muted reports whether people should hear no more about every one of these
// incidents: each is acknowledged or silenced past now. An empty list is not
// muted.
func Muted(ctx context.Context, db *sql.DB, ids []int64, now time.Time) bool {
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		var n int
		db.QueryRowContext(ctx, `SELECT count(*) FROM incidents WHERE id=? AND (acked_at IS NOT NULL OR silenced_until>?)`, id, now.UnixMilli()).Scan(&n)
		if n == 0 {
			return false
		}
	}
	return true
}
