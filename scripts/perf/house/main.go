// Command house turns the demo into a large house for scripts/perf/measure.mjs:
//
//	house agents <hub URL> <keys dir>   five simulated machines, over the real agent channel
//	house grow <farranest.db>           more monitors, and the machines' history (hub stopped)
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	_ "modernc.org/sqlite"

	"github.com/farravid/farranest/internal/agentproto"
)

const (
	perMachine = 18 // containers; with the demo's own 25, over 100
	monitors   = 85
	interval   = 30 * time.Second // the agent's default
)

var names = []string{"birch", "cedar", "maple", "rowan", "willow"}

func main() {
	var err error
	switch {
	case len(os.Args) == 4 && os.Args[1] == "agents":
		err = agents(os.Args[2], os.Args[3])
	case len(os.Args) == 3 && os.Args[1] == "grow":
		err = grow(os.Args[2])
	default:
		err = fmt.Errorf("usage: house agents <hub URL> <keys dir> | house grow <farranest.db>")
	}
	if err != nil {
		log.Fatal(err)
	}
}

// identity is what an agent keeps between runs.
type identity struct {
	Seed   []byte
	HubKey string
}

func agents(hub, dir string) error {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	csrf := ""
	post := func(path string, body, out any) error {
		b, _ := json.Marshal(body)
		r, _ := http.NewRequest("POST", hub+"/api/v1"+path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Farranest-CSRF", csrf)
		res, err := c.Do(r)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode >= 300 {
			return fmt.Errorf("POST %s: %s", path, res.Status)
		}
		return json.NewDecoder(res.Body).Decode(out)
	}
	var wg sync.WaitGroup
	for i, name := range names {
		file := filepath.Join(dir, name+".json")
		var id identity
		token := ""
		if b, err := os.ReadFile(file); err == nil {
			if err := json.Unmarshal(b, &id); err != nil {
				return err
			}
		} else {
			if csrf == "" {
				var s struct{ CSRF string }
				if err := post("/auth/login", map[string]string{"username": "admin", "password": "farranest-demo"}, &s); err != nil {
					return err
				}
				csrf = s.CSRF
			}
			var e struct{ Token, HubKey string }
			if err := post("/agents/enroll", struct{}{}, &e); err != nil {
				return err
			}
			_, key, _ := ed25519.GenerateKey(nil)
			id, token = identity{key.Seed(), e.HubKey}, e.Token
			b, _ := json.Marshal(id)
			if err := os.WriteFile(file, b, 0o600); err != nil {
				return err
			}
		}
		wg.Go(func() {
			// Spread over the interval, as machines that started on their own are.
			time.Sleep(time.Duration(i) * interval / time.Duration(len(names)))
			for {
				err := session(hub, i, id, token)
				log.Printf("%s: %v", name, err)
				token = ""
				time.Sleep(time.Second)
			}
		})
	}
	wg.Wait()
	return nil
}

func session(hub string, i int, id identity, token string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, _, err := websocket.Dial(ctx, strings.Replace(hub, "http", "ws", 1)+"/api/v1/agent/ws", nil)
	if err != nil {
		return err
	}
	pin, err := agentproto.DecodeKey(id.HubKey)
	if err != nil {
		return err
	}
	inv := agentproto.Inventory{
		Hostname: names[i], Name: names[i], OS: "linux", OSVersion: "Debian GNU/Linux 13", Arch: "amd64",
		Chassis: "server", Power: "always", AgentVersion: "demo", Interval: int(interval / time.Second),
	}
	t := agentproto.NewWS(ctx, ws)
	defer t.Close()
	s, err := agentproto.Dial(t, ed25519.NewKeyFromSeed(id.Seed), pin, token, inv)
	if err != nil {
		return err
	}
	m, err := s.RecvMsg()
	if err != nil {
		return err
	}
	var st agentproto.Status
	json.Unmarshal(m.Data, &st)
	if st.State != "accepted" {
		return fmt.Errorf("hub says %s: %s", st.State, st.Message)
	}
	log.Printf("%s: connected", names[i])
	errc := make(chan error, 1)
	go func() {
		for {
			m, err := s.RecvMsg()
			if err != nil {
				errc <- err
				return
			}
			if m.Type == "cmd" {
				s.SendMsg(agentproto.Message{Type: "result", ID: m.ID, Name: m.Name, Error: "simulated machine"})
			}
		}
	}()
	boot := time.Now().Add(-20 * 24 * time.Hour)
	for n := 0; ; n++ {
		out := []agentproto.Message{
			agentproto.Msg("metrics", metrics(i, boot)),
			agentproto.Msg("containers", containers(i, boot)),
		}
		if n%2 == 0 {
			out = append(out, agentproto.Msg("hello", inv), agentproto.Msg("units", units(boot)))
		}
		for _, m := range out {
			if err := s.SendMsg(m); err != nil {
				return err
			}
		}
		select {
		case err := <-errc:
			return err
		case <-time.After(interval):
		}
	}
}

func around(v float64) *float64 {
	v = math.Round(v*(0.9+0.2*rand.Float64())*10) / 10
	return &v
}

func metrics(i int, boot time.Time) agentproto.Metrics {
	up := int64(time.Since(boot).Seconds())
	const gib = 1 << 30
	mem := *around(6)
	pct := math.Round(mem/16*1000) / 10
	return agentproto.Metrics{
		At: time.Now().UnixMilli(), UptimeSeconds: &up,
		CPU: agentproto.CPU{Pct: around(12 + float64(i)), Load1: around(0.8), Cores: 8, TempC: around(48)},
		Mem: agentproto.Mem{UsedBytes: uint64(mem * gib), TotalBytes: 16 * gib, Pct: &pct},
		Disks: []agentproto.Disk{
			{Mount: "/", UsedBytes: 90 * gib, TotalBytes: 240 * gib, Pct: 37.5, ReadBps: around(2e5), WriteBps: around(9e5)},
			{Mount: "/srv", UsedBytes: 900 * gib, TotalBytes: 2000 * gib, Pct: 45, ReadBps: around(2e5), WriteBps: around(9e5)},
		},
		Net: agentproto.Net{RxBps: around(3e5), TxBps: around(1e5)},
	}
}

func containers(i int, boot time.Time) []agentproto.Container {
	healthy, started := "healthy", boot.UTC().Format(time.RFC3339)
	limit := uint64(1 << 30)
	out := make([]agentproto.Container, perMachine)
	for k := range out {
		name := fmt.Sprintf("app-%s-%02d", names[i], k+1)
		project := fmt.Sprintf("stack-%d", k/3+1)
		mem := uint64(*around(180) * (1 << 20))
		out[k] = agentproto.Container{
			ID: fmt.Sprintf("%064x", (i+1)*1000+k), Name: name, Image: "registry.example.com/" + name + ":1.4.2",
			State: "running", Health: &healthy, StartedAt: &started, Ports: []string{fmt.Sprintf("%d:8080/tcp", 9000+k)},
			ComposeProject: &project, ComposeService: &name,
			CPUPct: around(1.5), MemBytes: &mem, MemLimitBytes: &limit, NetRxBps: around(4000), NetTxBps: around(2500),
			Labels: map[string]string{
				"com.docker.compose.project": project, "com.docker.compose.service": name,
				"com.docker.compose.project.working_dir": "/srv/" + project,
			},
			ImageDigests: []string{fmt.Sprintf("registry.example.com/%s@sha256:%064x", name, k)},
			Networks:     []agentproto.ContainerNet{{Name: project + "_default", Driver: "bridge", IP: fmt.Sprintf("172.%d.0.%d", 18+k/3, k%3+2)}},
			NetworkMode:  project + "_default", ExposedPorts: []string{"8080/tcp"}, Created: started,
		}
	}
	return out
}

func units(boot time.Time) []agentproto.Unit {
	since := boot.UTC().Format(time.RFC3339)
	out := make([]agentproto.Unit, 40)
	for k := range out {
		out[k] = agentproto.Unit{Name: fmt.Sprintf("service-%02d.service", k+1), Description: "Simulated unit",
			ActiveState: "active", SubState: "running", Since: &since, Ports: []int{}}
	}
	return out
}

// grow copies the demo's healthy monitors, with their history and their
// service, until there are enough, and gives every simulated machine the
// history of the demo's server.
func grow(path string) error {
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Push monitors wait for a ping nobody would send to a copy.
	rows, err := tx.Query(`SELECT id FROM monitors m WHERE deleted_at IS NULL AND json_extract(config,'$.type') <> 'push'
		AND (SELECT status FROM heartbeats WHERE monitor_id=m.id ORDER BY t DESC LIMIT 1) = 'up'
		AND NOT EXISTS (SELECT 1 FROM incidents WHERE monitor_id=m.id AND ended_at IS NULL) ORDER BY id`)
	if err != nil {
		return err
	}
	var from []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		from = append(from, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(from) == 0 {
		return fmt.Errorf("the demo has no healthy monitors to copy")
	}
	var have int
	if err := tx.QueryRow(`SELECT count(*) FROM monitors WHERE deleted_at IS NULL`).Scan(&have); err != nil {
		return err
	}
	for n := 0; have+n < monitors; n++ {
		src, suffix := from[n%len(from)], fmt.Sprintf(" %d", n/len(from)+2)
		res, err := tx.Exec(`INSERT INTO monitors(config,state,created_at)
			SELECT json_set(config,'$.name',json_extract(config,'$.name')||?), state, created_at FROM monitors WHERE id=?`, suffix, src)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		for _, q := range []string{
			`INSERT INTO heartbeats(monitor_id,t,status,latency,message) SELECT ?1,t,status,latency,message FROM heartbeats WHERE monitor_id=?2`,
			`INSERT INTO rollups SELECT ?1,res,t,n,lat_min,lat_avg,lat_max,up_n,degraded_n,down_n,other_n,maint_n FROM rollups WHERE monitor_id=?2`,
			`INSERT INTO services(name,url,grp,icon,description,monitor_id,ord,created_at)
				SELECT name||?3,url,grp,icon,description,?1,ord+1000,created_at FROM services WHERE monitor_id=?2`,
		} {
			if _, err := tx.Exec(q, id, src, suffix); err != nil {
				return err
			}
		}
	}
	for _, name := range names {
		for _, q := range []string{
			`INSERT OR IGNORE INTO machine_metrics SELECT n.id,t,data FROM machine_metrics JOIN machines n ON n.name=?
				WHERE machine_id=(SELECT id FROM machines WHERE name='atlas')`,
			`INSERT OR IGNORE INTO machine_rollups SELECT n.id,res,t,data FROM machine_rollups JOIN machines n ON n.name=?
				WHERE machine_id=(SELECT id FROM machines WHERE name='atlas')`,
		} {
			res, err := tx.Exec(q, name)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return fmt.Errorf("no history copied to %s: is it enrolled?", name)
			}
		}
	}
	return tx.Commit()
}
