package uptime

import (
	"slices"
	"testing"
)

func TestLatenciesOfManyMonitors(t *testing.T) {
	te := newTestEngine(t)
	var ids []int64
	for range 3 {
		res, err := te.DB.Exec(`INSERT INTO monitors(config, state, created_at) VALUES('{}', '{}', 0)`)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}
	// Interleaved, as the checks write them.
	for i := range 4 {
		for n, id := range ids[:2] {
			if _, err := te.DB.Exec(`INSERT INTO heartbeats(monitor_id, t, status, latency) VALUES(?,?,'up',?)`, id, i, 10*n+i); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := te.Latencies(t.Context(), ids, 3)
	for i, want := range [][]float64{{1, 2, 3}, {11, 12, 13}, nil} {
		if !slices.Equal(got[ids[i]], want) {
			t.Errorf("monitor %d: %v, want %v", i, got[ids[i]], want)
		}
	}
}
