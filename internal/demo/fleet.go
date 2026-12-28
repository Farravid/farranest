package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// Phase 2 demo: atlas (the host, an AMD APU), tower (Linux PC with
// an RTX 4080, switched off), sam-laptop (waiting for approval) and study (a
// Windows PC, where the agent only measures).

const (
	gib = 1 << 30
	mib = 1 << 20
)

func f64(v float64) *float64 { return &v }
func u64(v uint64) *uint64   { return &v }
func i64(v int64) *int64     { return &v }
func str(v string) *string   { return &v }

// wave is a repeatable value around base: two sines, per-minute noise and,
// about one minute in forty, a short spike, so charts don't look synthetic.
func wave(t time.Time, base, amp, periodMin float64, phase float64) float64 {
	x := float64(t.Unix()) / 60 / periodMin * 2 * math.Pi
	v := base + amp*math.Sin(x+phase) + amp*0.35*math.Sin(3.3*x+phase*1.7)
	minute := float64(t.Unix() / 60)
	v += amp * 0.4 * (2*jitter(minute, phase) - 1)
	if jitter(minute, phase+7.1) > 0.975 {
		v += amp * 1.6
	}
	return v
}

// jitter is a repeatable pseudo-random number in [0, 1) for n and seed.
func jitter(n, seed float64) float64 {
	_, f := math.Modf(math.Abs(math.Sin(n*12.9898+seed*78.233) * 43758.5453))
	return f
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// atlasMetrics: busy evenings, an LLM loaded in GTT, /srv nearly full.
// Every ~13th reading the SMU does not answer: GPU values null and stale.
func atlasMetrics(t time.Time) (agentproto.Metrics, bool) {
	hour := float64(t.Hour()) + float64(t.Minute())/60
	evening := 0.0
	if hour > 18 && hour < 24 {
		evening = 12
	}
	cpu := clamp(wave(t, 20+evening, 9, 37, 0), 2, 98)
	busy := clamp(wave(t, 30+evening*2, 22, 11, 1), 0, 100)
	m := agentproto.Metrics{
		At:             t.UnixMilli(),
		UptimeSeconds:  i64(12*86400 + 3*3600),
		CPU:            agentproto.CPU{Pct: f64(cpu), Load1: f64(cpu / 100 * 16 * 0.45), Cores: 16, TempC: f64(clamp(wave(t, 58+cpu/5, 4, 23, 2), 35, 95))},
		Mem:            agentproto.Mem{UsedBytes: uint64(clamp(wave(t, 35, 2, 140, 0.4), 20, 60) * gib), TotalBytes: 64 * gib},
		Swap:           agentproto.Mem{UsedBytes: 300 * mib, TotalBytes: 8 * gib},
		MemPressurePct: f64(clamp(wave(t, 0.8, 1.4, 90, 0.4), 0, 100)),
		Disks: []agentproto.Disk{
			{Mount: "/", UsedBytes: 412 * gib, TotalBytes: 954 * gib, ReadBps: f64(1.1e6), WriteBps: f64(3.2e6)},
			{Mount: "/srv", UsedBytes: 7455 * gib, TotalBytes: 8192 * gib, ReadBps: f64(clamp(wave(t, 15e6, 9e6, 7, 0), 0, 1e9)), WriteBps: f64(2e6)},
		},
		Net: agentproto.Net{RxBps: f64(clamp(wave(t, 3e6, 2.4e6, 9, 0.7), 1e4, 1e9)), TxBps: f64(clamp(wave(t, 1.3e6, 1e6, 13, 0.2), 1e4, 1e9))},
		GPUs: []agentproto.GPU{{Index: 0, Vendor: "amd", Name: "Radeon 780M (gfx1103)", BusyPct: f64(busy),
			VRAMUsed: u64(420 * mib), VRAMTotal: u64(512 * mib), GTTUsed: u64(uint64(clamp(wave(t, 9.4, 1, 300, 0), 1, 30) * gib)), GTTTotal: u64(31 * gib),
			PowerW: f64(clamp(12+busy*0.75, 8, 120)), TempC: f64(clamp(44+busy*0.3, 35, 95))}},
	}
	for _, d := range []*agentproto.Mem{&m.Mem, &m.Swap} {
		d.Pct = f64(100 * float64(d.UsedBytes) / float64(d.TotalBytes))
	}
	for i := range m.Disks {
		m.Disks[i].Pct = 100 * float64(m.Disks[i].UsedBytes) / float64(m.Disks[i].TotalBytes)
	}
	if (t.Unix()/10)%13 == 0 {
		g := &m.GPUs[0]
		g.BusyPct, g.PowerW, g.TempC, g.Stale = nil, nil, nil, true
	}
	return m, true
}

// atlasSmart: an NVMe in good shape and the /srv hard disk, whose SATA cable
// started giving CRC errors three hours ago (a "Disk:" warning in the demo).
func atlasSmart(now time.Time) func(t time.Time) agentproto.SmartReport {
	return func(t time.Time) agentproto.SmartReport {
		hours := func(base int64) *int64 { return i64(base + int64(t.Sub(now.Add(-365*24*time.Hour)).Hours())) }
		crc := int64(0)
		if t.After(now.Add(-3 * time.Hour)) {
			crc = 2
		}
		v := func(n int) *int { return &n }
		nvme := agentproto.SmartDisk{ID: "Samsung_SSD_990_PRO_1TB-S6Z1NJ0W", Device: "/dev/nvme0n1", Type: "nvme", Model: "Samsung SSD 990 PRO 1TB",
			Serial: "S6Z1NJ0W000000", Firmware: "4B2QJXD7", CapacityBytes: 1000204886016, RotationRPM: nil, Health: "ok",
			TempC: f64(math.Round(clamp(wave(t, 41, 6, 180, 0.3), 30, 70))), PowerOnHours: hours(2100), PowerCycles: i64(412),
			Counters: map[string]int64{"criticalWarning": 0, "spare": 100, "spareThreshold": 10, "percentUsed": 3, "mediaErrors": 0, "errorLog": 0, "unsafeShutdowns": 9},
			SelfTest: &agentproto.SmartSelfTest{Type: "Short", Result: "Completed without error", Passed: true, Hours: i64(2900)},
			Attributes: []agentproto.SmartAttr{{Name: "Critical Warning", Raw: "0x00"}, {Name: "Temperature", Raw: "41"}, {Name: "Available Spare", Raw: "100"},
				{Name: "Available Spare Threshold", Raw: "10"}, {Name: "Percentage Used", Raw: "3"}, {Name: "Media and Data Integrity Errors", Raw: "0"},
				{Name: "Error Information Log Entries", Raw: "0"}, {Name: "Unsafe Shutdowns", Raw: "9"}}}
		hdd := agentproto.SmartDisk{ID: "WDC_WD80EFZZ-68BTXN0-WD-CA0DEMO8", Device: "/dev/sda", Type: "sat", Model: "WDC WD80EFZZ-68BTXN0",
			Serial: "WD-CA0DEMO8", Firmware: "81.00A81", CapacityBytes: 8001563222016, RotationRPM: v(5400), Health: "ok",
			TempC: f64(math.Round(clamp(wave(t, 36, 3, 600, 1.1), 28, 55))), PowerOnHours: hours(18400), PowerCycles: i64(57),
			Counters: map[string]int64{"reallocated": 0, "pending": 0, "uncorrectable": 0, "crc": crc, "errorLog": 0},
			SelfTest: &agentproto.SmartSelfTest{Type: "Extended offline", Result: "Completed without error", Passed: true, Hours: i64(26000)},
			Attributes: []agentproto.SmartAttr{
				{ID: 1, Name: "Raw_Read_Error_Rate", Value: v(200), Worst: v(200), Thresh: v(51), Raw: "0", Prefail: true},
				{ID: 5, Name: "Reallocated_Sector_Ct", Value: v(200), Worst: v(200), Thresh: v(140), Raw: "0", Prefail: true},
				{ID: 9, Name: "Power_On_Hours", Value: v(64), Worst: v(64), Thresh: v(0), Raw: "26800"},
				{ID: 194, Name: "Temperature_Celsius", Value: v(114), Worst: v(101), Thresh: v(0), Raw: "36"},
				{ID: 197, Name: "Current_Pending_Sector", Value: v(200), Worst: v(200), Thresh: v(0), Raw: "0"},
				{ID: 198, Name: "Offline_Uncorrectable", Value: v(100), Worst: v(253), Thresh: v(0), Raw: "0"},
				{ID: 199, Name: "UDMA_CRC_Error_Count", Value: v(200), Worst: v(200), Thresh: v(0), Raw: fmt.Sprint(crc)},
			}}
		return agentproto.SmartReport{At: t.UnixMilli(), Disks: []agentproto.SmartDisk{nvme, hdd}}
	}
}

// towerMetrics: the PC is on a few hours a day; today it was switched off 7 h ago.
func towerMetrics(off time.Time) func(t time.Time) (agentproto.Metrics, bool) {
	return func(t time.Time) (agentproto.Metrics, bool) {
		// On for the 5 hours before it was switched off, every day.
		if t.After(off) || off.Sub(t)%(24*time.Hour) > 5*time.Hour {
			return agentproto.Metrics{}, false
		}
		busy := clamp(wave(t, 55, 35, 17, 0.5), 0, 100)
		m := agentproto.Metrics{At: t.UnixMilli(),
			CPU:            agentproto.CPU{Pct: f64(clamp(wave(t, 25, 15, 21, 0), 1, 100)), Cores: 24},
			Mem:            agentproto.Mem{UsedBytes: uint64((16 + busy/100*14) * gib), TotalBytes: 64 * gib},
			Swap:           agentproto.Mem{UsedBytes: 1 * gib, TotalBytes: 16 * gib},
			MemPressurePct: f64(0),
			Disks:          []agentproto.Disk{{Mount: "/", UsedBytes: 1229 * gib, TotalBytes: 2048 * gib, Pct: 60}},
			Net:            agentproto.Net{RxBps: f64(6e6), TxBps: f64(4e5)},
			GPUs: []agentproto.GPU{{Index: 0, Vendor: "nvidia", Name: "NVIDIA GeForce RTX 4080", BusyPct: f64(busy),
				VRAMUsed: u64(uint64(clamp(busy/100*14, 1, 15.5) * gib)), VRAMTotal: u64(16 * gib), PowerW: f64(40 + busy*2.6), TempC: f64(38 + busy*0.35)}},
		}
		m.Mem.Pct = f64(float64(m.Mem.UsedBytes) / float64(m.Mem.TotalBytes) * 100)
		m.Swap.Pct = f64(6.25)
		return m, true
	}
}

// studyMetrics has what the agent for Windows measures: no load and no CPU temperature.
func studyMetrics(off time.Time) func(t time.Time) (agentproto.Metrics, bool) {
	return func(t time.Time) (agentproto.Metrics, bool) {
		// On for the 9 hours before it was switched off, every day.
		if t.After(off) || off.Sub(t)%(24*time.Hour) > 9*time.Hour {
			return agentproto.Metrics{}, false
		}
		mem := clamp(wave(t, 48, 12, 13, 1.1), 0, 100)
		return agentproto.Metrics{At: t.UnixMilli(),
			CPU:  agentproto.CPU{Pct: f64(clamp(wave(t, 18, 12, 19, 0.8), 1, 100)), Cores: 16},
			Mem:  agentproto.Mem{UsedBytes: uint64(mem / 100 * 32 * gib), TotalBytes: 32 * gib, Pct: f64(mem)},
			Swap: agentproto.Mem{UsedBytes: 1 * gib, TotalBytes: 8 * gib, Pct: f64(12.5)},
			Disks: []agentproto.Disk{{Mount: `C:\`, UsedBytes: 402 * gib, TotalBytes: 931 * gib, Pct: 43.2},
				{Mount: `D:\`, UsedBytes: 1210 * gib, TotalBytes: 1863 * gib, Pct: 64.9}},
			Net: agentproto.Net{RxBps: f64(clamp(wave(t, 9e5, 7e5, 11, 0.3), 1e4, 3e6)), TxBps: f64(1.2e5)},
			GPUs: []agentproto.GPU{{Index: 0, Vendor: "nvidia", Name: "NVIDIA GeForce RTX 3060", BusyPct: f64(clamp(wave(t, 22, 18, 17, 0.5), 0, 100)),
				VRAMUsed: u64(3 * gib), VRAMTotal: u64(12 * gib), PowerW: f64(clamp(wave(t, 48, 25, 17, 0.5), 14, 170)), TempC: f64(clamp(wave(t, 47, 8, 17, 0.5), 30, 83))}},
		}, true
	}
}

type ctr struct {
	name, image, project, health string
	mem                          float64 // GiB
	cpu                          float64
	state                        string
	restarts                     int
	startedAt                    time.Time
	ports                        []string
	digest                       string            // repo digest of the running image (phase 5)
	labels                       map[string]string // extra compose labels (farranest.update.*)
	// Phase 7 (homelab map).
	nets    []agentproto.ContainerNet
	mode    string
	exposed []string
	env     []agentproto.EnvHint
}

// host is atlas's Docker as the demo pretends it.
type host struct {
	mu  sync.Mutex
	cs  []*ctr
	rng *rand.Rand
}

func newHost(now time.Time) *host {
	defs := []struct {
		name, image, project, health string
		mem, cpu                     float64
		port                         string
	}{
		{"jellyfin", "jellyfin/jellyfin:latest", "media", "", 2.1, 6, "8096/tcp"},
		{"sonarr", "lscr.io/linuxserver/sonarr:4.0.16", "media", "", 0.4, 0.8, "8989/tcp"},
		{"radarr", "lscr.io/linuxserver/radarr:6.0.4", "media", "", 0.5, 0.9, "7878/tcp"},
		{"prowlarr", "lscr.io/linuxserver/prowlarr:2.1.5", "media", "", 0.2, 0.3, "9696/tcp"},
		{"qbittorrent", "lscr.io/linuxserver/qbittorrent:5.1.2", "media", "", 0.9, 3.5, ""},
		{"gluetun", "qmcgaw/gluetun:v3.40", "media", "healthy", 0.05, 0.3, "8080/tcp"},
		{"navidrome", "deluan/navidrome:0.58.0", "media", "", 0.15, 0.2, "4533/tcp"},
		{"immich-server", "ghcr.io/immich-app/immich-server:v2.2.3", "photos", "healthy", 1.6, 2, "2283/tcp"},
		{"immich-machine-learning", "ghcr.io/immich-app/immich-machine-learning:v2.2.3", "photos", "healthy", 3.2, 1, ""},
		{"immich-postgres", "postgres:16.4", "photos", "healthy", 0.4, 0.5, ""},
		{"immich-redis", "redis:7.4@" + demoDigest("redis-pin"), "photos", "", 0.03, 0.1, ""},
		{"nextcloud", "nextcloud:32.0.1-apache", "files", "", 0.8, 1.2, "8081/tcp"},
		{"paperless", "ghcr.io/paperless-ngx/paperless-ngx:2.19", "files", "healthy", 0.7, 0.9, "8000/tcp"},
		{"syncthing", "syncthing/syncthing:2.0", "files", "", 0.1, 0.4, "8384/tcp"},
		{"adguardhome", "adguard/adguardhome:v0.107.69", "network", "", 0.12, 0.3, "3000/tcp"},
		{"caddy", "caddy:2.10", "network", "", 0.08, 0.2, "443/tcp"},
		{"homeassistant", "ghcr.io/home-assistant/home-assistant:2026.11", "home", "", 0.9, 1.5, "8123/tcp"},
		{"zigbee2mqtt", "koenkk/zigbee2mqtt:2.7", "home", "", 0.2, 0.3, "8085/tcp"},
		{"mosquitto", "eclipse-mosquitto:2.0", "home", "", 0.02, 0.1, "1883/tcp"},
		{"forgejo", "codeberg.org/forgejo/forgejo:13", "infra", "", 0.3, 0.5, "3001/tcp"},
		{"vaultwarden", "vaultwarden/server:1.34.3", "infra", "", 0.05, 0.1, "8222/tcp"},
		{"grafana", "grafana/grafana:12.3", "infra", "", 0.25, 0.6, "3002/tcp"},
		{"stirling-pdf", "stirlingtools/stirling-pdf:1.5", "tools", "", 0.6, 0.2, "8090/tcp"},
		{"speedtest-tracker", "lscr.io/linuxserver/speedtest-tracker:1.6", "tools", "", 0, 0, ""},
		{"farranest", "ghcr.io/farravid/farranest:latest", "infra", "healthy", 0.1, 0.4, "8080/tcp"},
	}
	h := &host{rng: rand.New(rand.NewPCG(21, 4))}
	for i, d := range defs {
		c := &ctr{name: d.name, image: d.image, project: d.project, health: d.health, mem: d.mem, cpu: d.cpu, state: "running",
			startedAt: now.Add(-time.Duration(3+i%5) * 24 * time.Hour), digest: imageDigest(d.image)}
		switch d.name {
		case "jellyfin":
			c.digest = demoDigest("jellyfin-old") // "latest" has moved on since it was pulled
		case "immich-postgres":
			// Postgres numbers majors with one number: 16.x is the same major.
			c.labels = map[string]string{"farranest.update.constraint": "~16"}
		case "farranest":
			c.labels = map[string]string{"farranest.self": "true"}
		case "immich-server":
			c.labels = map[string]string{"farranest.login": "Authelia"} // it asks for it itself (OIDC)
		}
		if d.port != "" {
			c.ports = []string{d.port}
		}
		switch d.name {
		case "speedtest-tracker":
			c.state, c.startedAt = "exited", now.Add(-26*time.Hour)
		case "vaultwarden":
			c.restarts, c.startedAt = 4, now.Add(-6*time.Hour)
		}
		h.cs = append(h.cs, c)
	}
	h.topology()
	return h
}

// Phase 7: atlas's Docker networks, network modes, internal ports,
// depends_on and the environment hints the homelab map reads.
var demoNets = []struct {
	name, prefix string
	members      []string
}{
	{"proxy", "172.20", []string{"caddy", "adguardhome", "immich-server", "nextcloud", "paperless", "jellyfin", "forgejo", "vaultwarden", "grafana", "sonarr", "radarr", "prowlarr", "navidrome", "syncthing", "stirling-pdf", "gluetun", "farranest"}},
	{"photos_default", "172.21", []string{"immich-server", "immich-machine-learning", "immich-postgres", "immich-redis"}},
	{"media_default", "172.22", []string{"sonarr", "radarr", "prowlarr", "gluetun", "navidrome"}},
	{"home_default", "172.23", []string{"zigbee2mqtt", "mosquitto"}},
	{"files_default", "172.24", []string{"nextcloud", "paperless", "syncthing"}},
}

var demoExposed = map[string][]string{
	"jellyfin": {"8096/tcp"}, "sonarr": {"8989/tcp"}, "radarr": {"7878/tcp"}, "prowlarr": {"9696/tcp"},
	"qbittorrent": {"8080/tcp"}, "gluetun": {"8080/tcp", "8888/tcp"}, "navidrome": {"4533/tcp"},
	"immich-server": {"2283/tcp"}, "immich-machine-learning": {"3003/tcp"}, "immich-postgres": {"5432/tcp"}, "immich-redis": {"6379/tcp"},
	"nextcloud": {"80/tcp"}, "paperless": {"8000/tcp"}, "syncthing": {"8384/tcp"},
	"adguardhome": {"3000/tcp", "53/udp"}, "caddy": {"443/tcp", "80/tcp"},
	"homeassistant": {"8123/tcp"}, "zigbee2mqtt": {"8080/tcp"}, "mosquitto": {"1883/tcp"},
	"forgejo": {"22/tcp", "3000/tcp"}, "vaultwarden": {"80/tcp"}, "grafana": {"3000/tcp"},
	"stirling-pdf": {"8080/tcp"}, "speedtest-tracker": {"80/tcp"}, "farranest": {"8080/tcp"},
}

// The compose service names Immich's own compose file uses.
var demoAliases = map[string]string{"immich-postgres": "database", "immich-redis": "redis"}

func (h *host) topology() {
	next := map[string]int{}
	for _, n := range demoNets {
		for _, name := range n.members {
			c := h.find(name)
			if c == nil {
				continue
			}
			next[n.name]++
			cn := agentproto.ContainerNet{Name: n.name, Driver: "bridge", IP: fmt.Sprintf("%s.0.%d", n.prefix, next[n.name]+1),
				Subnet: n.prefix + ".0.0/16", Gateway: n.prefix + ".0.1", Aliases: []string{name}}
			if a := demoAliases[name]; a != "" {
				cn.Aliases = append(cn.Aliases, a)
			}
			c.nets = append(c.nets, cn)
		}
	}
	deps := map[string]string{
		"immich-server": "immich-postgres:service_healthy:false,immich-redis:service_started:false",
		"qbittorrent":   "gluetun:service_healthy:true",
		"zigbee2mqtt":   "mosquitto:service_started:false",
	}
	for _, c := range h.cs {
		c.exposed = demoExposed[c.name]
		if d := deps[c.name]; d != "" {
			if c.labels == nil {
				c.labels = map[string]string{}
			}
			c.labels["com.docker.compose.depends_on"] = d
		}
		switch c.name {
		case "qbittorrent":
			c.mode = "container:gluetun"
		case "homeassistant":
			c.mode = "host"
		case "immich-server":
			c.env = []agentproto.EnvHint{{Key: "DB_HOSTNAME", Value: "immich-postgres"}, {Key: "REDIS_HOSTNAME", Value: "immich-redis"}}
		case "zigbee2mqtt":
			c.env = []agentproto.EnvHint{{Key: "ZIGBEE2MQTT_CONFIG_MQTT_SERVER", Value: "mqtt://mosquitto:1883"}}
		case "grafana":
			c.env = []agentproto.EnvHint{{Key: "GF_SERVER_ROOT_URL", Value: "https://grafana.home.arpa"}}
		}
		if c.mode == "" && len(c.nets) == 0 {
			c.mode = "bridge"
		}
		if c.mode == "" && len(c.nets) > 0 {
			// Compose's default: the first network the service joins.
			c.mode = c.nets[0].Name
			for _, n := range c.nets {
				if strings.HasSuffix(n.Name, "_default") {
					c.mode = n.Name
				}
			}
		}
	}
}

func (h *host) find(name string) *ctr {
	for _, c := range h.cs {
		if c.name == name {
			return c
		}
	}
	return nil
}

func (h *host) Snapshot(ctx context.Context) ([]agentproto.Container, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]agentproto.Container, 0, len(h.cs))
	for i, c := range h.cs {
		ct := agentproto.Container{ID: fmt.Sprintf("%012x", 0xa71a5000+i), Name: c.name, Image: c.image, State: c.state, RestartCount: c.restarts,
			Ports: append([]string{}, c.ports...), ComposeProject: str(c.project), ComposeService: str(c.name),
			Labels: map[string]string{"com.docker.compose.project": c.project, "com.docker.compose.service": c.name,
				"com.docker.compose.project.working_dir":  "/srv/stacks/" + c.project,
				"com.docker.compose.project.config_files": "/srv/stacks/" + c.project + "/compose.yaml"},
			ImageDigests: []string{repoOf(c.image) + "@" + c.digest}}
		for k, v := range c.labels {
			ct.Labels[k] = v
		}
		ct.NetworkMode, ct.EnvHints = c.mode, c.env
		ct.ExposedPorts = append([]string{}, c.exposed...)
		for _, n := range c.nets {
			n.Aliases = append([]string{}, n.Aliases...)
			ct.Networks = append(ct.Networks, n)
		}
		if c.ports == nil {
			ct.Ports = []string{}
		}
		if c.health != "" && c.state == "running" {
			ct.Health = str(c.health)
		}
		s := c.startedAt.UTC().Format(time.RFC3339)
		ct.StartedAt, ct.Created = &s, s
		if c.state == "running" {
			ct.CPUPct = f64(math.Round(c.cpu*(0.6+0.8*h.rng.Float64())*10) / 10)
			ct.MemBytes = u64(uint64(c.mem * (0.95 + 0.1*h.rng.Float64()) * gib))
			ct.NetRxBps = f64(math.Round(h.rng.Float64() * 200_000))
			ct.NetTxBps = f64(math.Round(h.rng.Float64() * 120_000))
			if c.name == "immich-machine-learning" {
				ct.MemLimitBytes = u64(8 * gib)
			}
		} else {
			ct.ExitCode = 0
		}
		out = append(out, ct)
	}
	return out, nil
}

func (h *host) Action(ctx context.Context, name, action string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.find(name)
	if c == nil {
		return errors.New("docker " + action + ": 404 no such container")
	}
	switch action {
	case "stop":
		c.state = "exited"
	case "start", "restart":
		c.state, c.startedAt = "running", time.Now()
	}
	return nil
}

var logTemplates = map[string][]string{
	"jellyfin":    {"[INF] Playback started: user \"living-room\" item \"Sample Movie\"", "[INF] Transcoding with VAAPI on /dev/dri/renderD128: h264 → hevc 1080p", "[INF] ScheduledTask \"Scan media library\" completed after 0 minute(s) and 41 seconds"},
	"paperless":   {"[INFO] [paperless.consumer] Consuming invoice-2026-11.pdf", "[INFO] [paperless.tasks] Document 1482 created", "[WARNING] [paperless.auth] Request without session redirected to the login page"},
	"vaultwarden": {"[INFO] Rocket has launched from http://0.0.0.0:80", "[INFO] GET /api/sync 200", "[WARN] Websocket connection closed by client"},
	"caddy":       {`{"level":"info","logger":"http.log.access","msg":"handled request","status":200,"host":"photos.home.arpa"}`, `{"level":"info","logger":"tls","msg":"certificate is valid","identifiers":["*.home.arpa"]}`},
}

func (h *host) line(name string, t time.Time) agentproto.LogLine {
	h.mu.Lock()
	r := h.rng.IntN(1000)
	h.mu.Unlock()
	tpl := logTemplates[name]
	if tpl == nil {
		tpl = []string{fmt.Sprintf("[info] %s: request served in %d ms", name, 5+r%80), fmt.Sprintf("[info] %s: health check ok", name), fmt.Sprintf("[debug] %s: cache hit ratio 0.%02d", name, 10+r%89)}
	}
	l := tpl[r%len(tpl)]
	stream := "stdout"
	if strings.Contains(l, "WARN") || strings.Contains(l, "ERROR") {
		stream = "stderr"
	}
	return agentproto.LogLine{T: t.UnixMilli(), Stream: stream, Line: l}
}

func (h *host) Logs(ctx context.Context, name string, n int) ([]agentproto.LogLine, error) {
	h.mu.Lock()
	c := h.find(name)
	h.mu.Unlock()
	if c == nil {
		return nil, errors.New("docker logs: 404 no such container")
	}
	n = min(n, 300)
	now := time.Now()
	out := []agentproto.LogLine{}
	for i := n; i > 0; i-- {
		out = append(out, h.line(name, now.Add(-time.Duration(i)*9*time.Second)))
	}
	return out, nil
}

func (h *host) Follow(ctx context.Context, name string, tail int, since int64, fn func(agentproto.LogLine)) error {
	h.mu.Lock()
	c := h.find(name)
	h.mu.Unlock()
	if c == nil {
		return errors.New("docker logs: 404 no such container")
	}
	t := time.NewTicker(1300 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-t.C:
			h.mu.Lock()
			running := c.state == "running"
			h.mu.Unlock()
			if running {
				fn(h.line(name, now))
			}
		}
	}
}

// agent answers atlas's systemd commands as farranest-agent would.
type agent struct {
	mu      sync.Mutex
	units   []agentproto.Unit
	files   map[string]string    // compose files changed, by app
	stop    chan struct{}        // ends the approved command that runs
	changes map[string][2]string // app and what its file was, by change
}

func since(t time.Time) *string { s := t.UTC().Format(time.RFC3339); return &s }
func pid(n int) *int            { return &n }

func newAgent(now time.Time) *agent {
	return &agent{stop: make(chan struct{}), units: []agentproto.Unit{
		{Name: "ollama.service", Description: "Ollama (local models on the GPU)", ActiveState: "active", SubState: "running", Since: since(now.Add(-48 * time.Hour)), Restarts: 1, MainPID: pid(2214), Ports: []int{11434}, Restartable: true},
		{Name: "smbd.service", Description: "Samba SMB Daemon", ActiveState: "active", SubState: "running", Since: since(now.Add(-12 * 24 * time.Hour)), MainPID: pid(1408), Ports: []int{139, 445}, Restartable: true},
		{Name: "cockpit.service", Description: "Cockpit Web Service", ActiveState: "active", SubState: "running", Since: since(now.Add(-3 * time.Hour)), MainPID: pid(90211), Ports: []int{9090}},
		{Name: "ssh.service", Description: "OpenBSD Secure Shell server", ActiveState: "active", SubState: "running", Since: since(now.Add(-12 * 24 * time.Hour)), MainPID: pid(1201), Ports: []int{22}},
		{Name: "restic-backup.service", Description: "Nightly restic backup", ActiveState: "inactive", SubState: "dead", Since: since(backupEnd(now)), Ports: []int{}},
		{Name: "farranest-agent.service", Description: "Farranest agent", ActiveState: "active", SubState: "running", Since: since(now.Add(-12 * 24 * time.Hour)), MainPID: pid(1022), Ports: []int{}},
	}}
}

// command takes long enough to be stopped from its card.
func (a *agent) command(ctx context.Context, args any) (json.RawMessage, error) {
	printed := "Vacuuming done, freed 1.6G of archived journals from /var/log/journal.\n"
	if b, _ := json.Marshal(args); strings.Contains(string(b), pruneImages) {
		printed = "Total reclaimed space: 41.2GB\n"
	}
	select {
	case <-time.After(6 * time.Second):
		return json.Marshal(agentproto.CommandResult{Printed: printed})
	case <-a.stop:
		return json.Marshal(agentproto.CommandResult{Exit: -1, Ended: "stopped"})
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *agent) Call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	if !agentproto.Commands[name] {
		return nil, errors.New("unknown_command")
	}
	switch name {
	case "command.run":
		return a.command(ctx, args)
	case "command.stop":
		select {
		case a.stop <- struct{}{}:
			return nil, nil
		default:
			return nil, &fleet.RemoteError{Msg: "that command is not running"}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var u agentproto.UnitArgs
	if b, err := json.Marshal(args); err == nil {
		json.Unmarshal(b, &u)
	}
	if look := strings.HasPrefix(name, "look."); look || strings.HasPrefix(name, "edit.") {
		answer := a.edit
		if look {
			answer = a.look
		}
		v, err := answer(name, args)
		if err != nil {
			return nil, &fleet.RemoteError{Msg: err.Error()}
		}
		return json.Marshal(v)
	}
	switch name {
	case "units.status":
		return json.Marshal(a.units)
	case "units.restart":
		for i := range a.units {
			if a.units[i].Name == u.Unit {
				if !a.units[i].Restartable {
					return nil, errors.New("this unit is not in units.restartable")
				}
				a.units[i].Restarts++
				a.units[i].Since = since(time.Now())
				a.units[i].ActiveState, a.units[i].SubState = "active", "running"
				return nil, nil
			}
		}
		return nil, errors.New("unknown unit")
	case "jobs.run", "tasks.apply":
		return json.Marshal(agentproto.TasksApplyResult{})
	case "restic.snapshots":
		var out []agentproto.ResticSnapshot
		now := time.Now()
		for i := 0; i < 40; i++ {
			t := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, now.Location()).AddDate(0, 0, -i)
			if t.After(now) {
				continue
			}
			id := fmt.Sprintf("%08x%056x", 0x4f9c1a2e+i*7919, i)
			out = append(out, agentproto.ResticSnapshot{ID: id, ShortID: id[:8], Time: t.UnixMilli(), Hostname: "atlas", Tags: []string{"nightly"}, Paths: []string{"/srv/photos", "/srv/documents"},
				Summary: &agentproto.ResticSummary{TotalFiles: 413000 + int64(i*41), TotalBytes: 612 << 30, DataAdded: int64(300+(i*733)%2200) << 20, DurationMs: int64(33+(i*7)%19) * 60_000}})
		}
		return json.Marshal(out)
	case "restic.stats":
		return json.Marshal(agentproto.ResticRepoStats{TotalSize: 498 << 30, TotalUncompressedSize: 641 << 30, CompressionRatio: 1.29, Snapshots: 38})
	case "restic.ls":
		var a agentproto.ResticArgs
		if b, err := json.Marshal(args); err == nil {
			json.Unmarshal(b, &a)
		}
		if a.Path == "/" {
			return json.Marshal([]agentproto.ResticNode{{Name: "srv", Type: "dir", Path: "/srv"}})
		}
		if a.Path == "/srv" {
			return json.Marshal([]agentproto.ResticNode{{Name: "documents", Type: "dir", Path: "/srv/documents"}, {Name: "photos", Type: "dir", Path: "/srv/photos"}})
		}
		return json.Marshal([]agentproto.ResticNode{
			{Name: "2026", Type: "dir", Path: a.Path + "/2026", Mtime: time.Now().Add(-24 * time.Hour).UnixMilli()},
			{Name: "tax-return-2025.pdf", Type: "file", Path: a.Path + "/tax-return-2025.pdf", Size: 812_331, Mtime: time.Now().AddDate(0, -5, 0).UnixMilli()},
			{Name: "lease-agreement.pdf", Type: "file", Path: a.Path + "/lease-agreement.pdf", Size: 2_331_004, Mtime: time.Now().AddDate(-1, 0, 0).UnixMilli()},
		})
	case "restic.init":
		return json.Marshal(agentproto.ResticInit{State: agentproto.ResticCreated})
	case "restic.check":
		return json.Marshal(agentproto.ResticCheck{OK: true, Unlocked: false, Output: "no errors were found"})
	case "restic.restore":
		return json.Marshal(agentproto.ResticRestore{Target: "/var/restores/" + time.Now().Format("20060102-1504") + "-4f9c1a2e", Files: 3, Bytes: 3_143_335})
	case "tasks.inspect":
		return json.Marshal(agentproto.TaskDef{Name: "kuma-push", Title: "Push heartbeats to Uptime Kuma", Kind: "task", Schedule: "every 1min", Enabled: true,
			Script:   "#!/bin/bash\n# Before: /usr/local/bin/kuma-push (unit kuma-push.service)\nset -euo pipefail\nwhile read -r kind target token; do\n  curl -fsS -m 5 \"$target\" >/dev/null && state=up || state=down\n  curl -fsS -m 5 \"https://kuma.home.arpa/api/push/$token?status=$state\" >/dev/null\ndone < /etc/kuma-push/checks\n",
			Replaces: "kuma-push.service"})
	case "units.logs":
		n := min(max(u.Lines, 1), 300)
		now := time.Now()
		var out []agentproto.LogLine
		for i := n; i > 0; i-- {
			t := now.Add(-time.Duration(i) * 47 * time.Second)
			line := fmt.Sprintf("%s[%d]: %s", strings.TrimSuffix(u.Unit, ".service"), 1000+i, []string{"started worker", "listening", "request ok", "model loaded on ROCm device gfx1103"}[i%4])
			if strings.HasPrefix(u.Unit, "restic-") {
				line = []string{"Files: 1203 new, 88 changed, 412991 unmodified", "Added to the repository: 2.4 GiB", "snapshot 4f9c1a2e saved"}[i%3]
			}
			out = append(out, agentproto.LogLine{T: t.UnixMilli(), Stream: "journal", Line: line})
		}
		return json.Marshal(out)
	}
	return nil, errors.New("this machine does not report containers through the agent")
}

func (a *agent) Stream(ctx context.Context, name string, args any, fn func(agentproto.LogLine)) error {
	<-ctx.Done()
	return nil
}

// SeedFleet creates the demo machines once and keeps atlas reporting.
// demoHost is atlas's Docker, shared with the updates demo (a deploy changes it).
var demoHost *host

var demoAddrs = map[string][]agentproto.Addr{
	"atlas":      {{Iface: "eth0", CIDR: "192.0.2.10/24", MAC: "9c:6b:00:31:5a:10"}, {Iface: "tailscale0", CIDR: "100.64.12.10/32"}},
	"tower":      {{Iface: "Ethernet", CIDR: "192.0.2.20/24", MAC: "04:42:1a:88:3d:20"}},
	"sam-laptop": {{Iface: "tailscale0", CIDR: "100.64.12.21/32"}, {Iface: "wlp0s20f3", CIDR: "192.0.2.21/24", MAC: "a4:c3:f0:62:91:aa"}},
	"study":      {{Iface: "Ethernet", CIDR: "192.0.2.22/24", MAC: "d8:bb:c1:47:0e:22"}},
}

func SeedFleet(ctx context.Context, f *fleet.Fleet, now time.Time) error {
	h := newHost(now)
	demoHost = h
	ag := newAgent(now)
	var atlas int64
	for _, m := range f.Machines() {
		if m.Local {
			atlas = m.ID
		}
	}
	if atlas == 0 {
		var err error
		first, _ := atlasMetrics(now)
		atlas, err = f.PutDemoMachine(ctx, fleet.DemoMachine{Name: "atlas", Hostname: "atlas.home.arpa", OS: "linux", OSVersion: "Ubuntu 24.04.3 LTS", Chassis: "mini-pc", Arch: "amd64",
			Power: "always", Approval: "approved", AgentVersion: "0.2.0", Local: true, Fingerprint: "SHA256:q3VtR8demoatlasF8a1", LastSeen: now, Latest: &first, Units: ag.units})
		if err != nil {
			return err
		}
		if err := f.BackfillMetrics(ctx, atlas, now, atlasMetrics); err != nil {
			return err
		}
		if err := f.BackfillSmart(ctx, atlas, now, atlasSmart(now)); err != nil {
			return err
		}
		off := now.Add(-7 * time.Hour)
		last, _ := towerMetrics(off)(off.Add(-time.Minute))
		tower, err := f.PutDemoMachine(ctx, fleet.DemoMachine{Name: "tower", Hostname: "TOWER", OS: "linux", OSVersion: "Ubuntu 24.04 LTS", Chassis: "desktop", Arch: "amd64",
			Power: "intermittent", Approval: "approved", AgentVersion: "0.2.0", Fingerprint: "SHA256:Lm0pdemotorre7Qe2", LastSeen: off, ByeAt: off, Latest: &last})
		if err != nil {
			return err
		}
		if err := f.BackfillMetrics(ctx, tower, now, towerMetrics(off)); err != nil {
			return err
		}
		sam := agentproto.Metrics{At: now.UnixMilli(),
			CPU:            agentproto.CPU{Pct: f64(12), Load1: f64(0.8), Cores: 8, TempC: f64(52)},
			Mem:            agentproto.Mem{UsedBytes: 9 * gib, TotalBytes: 16 * gib, Pct: f64(56.25)},
			Swap:           agentproto.Mem{TotalBytes: 4 * gib, Pct: f64(0)},
			MemPressurePct: f64(0),
			Disks:          []agentproto.Disk{{Mount: "/", UsedBytes: 210 * gib, TotalBytes: 512 * gib, Pct: 41}},
			Net:            agentproto.Net{RxBps: f64(2e5), TxBps: f64(5e4)}}
		if _, err := f.PutDemoMachine(ctx, fleet.DemoMachine{Name: "sam-laptop", Hostname: "sam-laptop", OS: "linux", OSVersion: "Fedora 43", Chassis: "laptop", Arch: "amd64",
			Power: "intermittent", Approval: "pending", AgentVersion: "0.2.0", Fingerprint: "SHA256:9cRzdemoanakT40", LastSeen: now.Add(-30 * time.Second), Latest: &sam}); err != nil {
			return err
		}
		away := now.Add(-40 * time.Minute)
		lastStudy, _ := studyMetrics(away)(away.Add(-time.Minute))
		study, err := f.PutDemoMachine(ctx, fleet.DemoMachine{Name: "study", Hostname: "STUDY", OS: "windows", OSVersion: "Windows 11 Pro 24H2", Chassis: "desktop", Arch: "amd64",
			Power: "intermittent", Approval: "approved", AgentVersion: "0.2.0", Fingerprint: "SHA256:Wn4rdemoestudio2Kc", LastSeen: away, ByeAt: away, Latest: &lastStudy})
		if err != nil {
			return err
		}
		if err := f.BackfillMetrics(ctx, study, now, studyMetrics(away)); err != nil {
			return err
		}
		if err := checkFromMachines(ctx, f, map[string]int64{"atlas": atlas, "tower": tower}); err != nil {
			return err
		}
	}
	// Phase 7: addresses as each agent reports them (also for databases from
	// before the map existed).
	for _, m := range f.Machines() {
		if a, ok := demoAddrs[m.Name]; ok {
			f.SetAddrs(ctx, m.ID, a, "192.0.2.1")
		}
	}
	f.Host = h
	f.AttachPeer(ctx, atlas, ag)
	f.SetUnits(ctx, atlas, ag.units)
	f.CreateRepo(ctx, fleet.RepoInput{MachineID: atlas, Name: "Photos and documents (B2)", URL: "rclone:b2:atlas-backups", PasswordFile: "/root/.restic/pass"}, User) // already there after the first run
	f.CreateRepo(ctx, fleet.RepoInput{MachineID: atlas, Name: "USB disk", URL: "/mnt/usb/restic", PasswordFile: "/root/usb.pass"}, User)
	documents := documentsTask(ctx, f, atlas)
	for _, d := range append(atlasTasks(), documents) {
		f.CreateTask(ctx, atlas, d, User) // already there after the first run: ErrTaskExists
	}
	copyTask := fleet.CopyTaskName(documents.Name, documents.Plan.CopyTo[0].Repo)
	f.IngestJobs(ctx, atlas, atlasJobs(now, copyTask))
	f.IngestPackages(ctx, atlas, atlasPackages(now))
	f.StartHost(ctx)
	go func() {
		var lastSmart time.Time
		lastJobs := now
		tk := time.NewTicker(10 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case t := <-tk.C:
				m, _ := atlasMetrics(t)
				f.Ingest(ctx, atlas, m)
				// The five-minute jobs need fresh runs, or their next run is soon in the past and shows as unknown.
				if t.Sub(lastJobs) >= time.Minute {
					f.IngestJobs(ctx, atlas, atlasJobs(t, copyTask))
					lastJobs = t
				}
				if t.Sub(lastSmart) >= 30*time.Minute {
					f.IngestSmart(ctx, atlas, atlasSmart(now)(t))
					lastSmart = t
				}
			}
		}
	}()
	go linkServiceContainers(ctx, f)
	return nil
}

// linkServiceContainers ties each Docker card to its container's monitor, as
// accepting a discovered container does, so the Overview shows what the card's
// containers use. The container monitors appear with the first snapshot.
func linkServiceContainers(ctx context.Context, f *fleet.Fleet) {
	for range 30 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		rows, err := f.DB.QueryContext(ctx, `SELECT id, source_ref FROM services WHERE source='docker' AND source_ref<>?`, hubRef)
		if err != nil {
			return
		}
		want := map[string]int64{}
		for rows.Next() {
			var id int64
			var ref string
			if rows.Scan(&id, &ref) == nil {
				_, name, _ := strings.Cut(ref, "/")
				want[name] = id
			}
		}
		rows.Close()
		left := len(want)
		for _, v := range f.Engine.Views() {
			id, ok := want[v.Target]
			if !ok || v.Type != "docker" {
				continue
			}
			if v.ServiceID == nil {
				cfg := v.Config
				cfg.ServiceID = &id
				if _, err := f.Engine.Update(ctx, cfg); err != nil {
					continue
				}
			}
			left--
		}
		if left <= 0 {
			return
		}
	}
}

// checkFromMachines points the profiles with a machine at it.
func checkFromMachines(ctx context.Context, f *fleet.Fleet, ids map[string]int64) error {
	for _, v := range f.Engine.Views() {
		p := byName(v.Name)
		if p == nil || p.from == "" {
			continue
		}
		cfg := v.Config
		cfg.CheckFrom = ids[p.from]
		if _, err := f.Engine.Update(ctx, cfg); err != nil {
			return err
		}
	}
	return nil
}
